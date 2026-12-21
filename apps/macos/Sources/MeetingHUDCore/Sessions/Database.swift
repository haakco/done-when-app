import Foundation
import SQLite3

// SQLite copies Swift string storage before the bind call returns (SQLITE_TRANSIENT).
private let sqliteTransient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)

public enum DatabaseError: Error, CustomStringConvertible {
    case open(String)
    case prepare(String, sql: String)
    case bind(String, sql: String)
    case step(String, sql: String)

    public var description: String {
        switch self {
        case .open(let m): "Could not open meeting-hud.db: \(m)"
        case .prepare(let m, let sql): "SQL prepare failed (\(m)): \(sql)"
        case .bind(let m, let sql): "SQL bind failed (\(m)): \(sql)"
        case .step(let m, let sql): "SQL failed (\(m)): \(sql)"
        }
    }
}

/// A value bindable to a statement parameter.
public enum SQLValue: Sendable {
    case text(String)
    case int(Int)
    case null
}

/// One row, keyed by column name. Columns the query didn't select are absent.
public struct Row: Sendable {
    private let values: [String: SQLValue]

    init(values: [String: SQLValue]) { self.values = values }

    func isNull(_ column: String) -> Bool {
        if case .null = values[column] { return true }
        return false
    }

    public func string(_ column: String) -> String? {
        if case .text(let s) = values[column] ?? .null { return s }
        return nil
    }

    public func int(_ column: String) -> Int? {
        switch values[column] ?? .null {
        case .int(let i): return i
        case .text(let s): return Int(s)
        case .null: return nil
        }
    }

    public func date(_ column: String) -> Date? {
        string(column).flatMap(ISO8601.date(from:))
    }
}

/// A minimal SQLite3 wrapper. Existing databases retain their schema; new
/// databases create the same tables with `IF NOT EXISTS`.
public final class Database: @unchecked Sendable {
    private let handle: OpaquePointer
    private let lock = NSRecursiveLock()
    private var transactionDepth = 0
    private let isReadOnly: Bool

    public init(path: URL) throws {
        var db: OpaquePointer?
        let flags = SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_FULLMUTEX
        guard sqlite3_open_v2(path.path(percentEncoded: false), &db, flags, nil) == SQLITE_OK, let db else {
            let message = db.map { String(cString: sqlite3_errmsg($0)) } ?? "unknown error"
            sqlite3_close_v2(db)
            throw DatabaseError.open(message)
        }
        handle = db
        isReadOnly = false
        // WAL permits concurrent readers. The busy timeout lets a brief write
        // lock clear instead of immediately failing.
        sqlite3_busy_timeout(db, 3000)
        try execute("PRAGMA journal_mode = WAL;")
        try execute("PRAGMA foreign_keys = ON;")
        try transaction { try execute(Self.schemaSQL) }
    }

    /// Open an existing SQLite database strictly read-only without modifying
    /// schema or WAL state. Used for importing legacy workspaces.
    public init(readOnlyPath path: URL) throws {
        var db: OpaquePointer?
        let flags = SQLITE_OPEN_READONLY | SQLITE_OPEN_FULLMUTEX
        guard sqlite3_open_v2(path.path(percentEncoded: false), &db, flags, nil) == SQLITE_OK, let db else {
            let message = db.map { String(cString: sqlite3_errmsg($0)) } ?? "unknown error"
            sqlite3_close_v2(db)
            throw DatabaseError.open(message)
        }
        handle = db
        isReadOnly = true
        sqlite3_busy_timeout(db, 3000)
    }

    deinit { sqlite3_close_v2(handle) }

    public func execute(_ sql: String) throws {
        lock.lock()
        defer { lock.unlock() }
        var errorPointer: UnsafeMutablePointer<CChar>?
        guard sqlite3_exec(handle, sql, nil, nil, &errorPointer) == SQLITE_OK else {
            let message = errorPointer.map { String(cString: $0) } ?? "unknown error"
            sqlite3_free(errorPointer)
            throw DatabaseError.step(message, sql: sql)
        }
    }

    /// Own the writer lock before reading state used by a compound command.
    /// Re-entrant calls join the outermost transaction so nested repository
    /// helpers remain atomic without issuing nested `BEGIN IMMEDIATE`.
    func transaction<T>(_ body: () throws -> T) throws -> T {
        lock.lock()
        defer { lock.unlock() }
        precondition(!isReadOnly, "Cannot start a write transaction on a read-only database")
        if transactionDepth > 0 {
            transactionDepth += 1
            defer { transactionDepth -= 1 }
            return try body()
        }
        try execute("BEGIN IMMEDIATE")
        transactionDepth = 1
        defer { transactionDepth = 0 }
        do {
            let value = try body()
            try execute("COMMIT")
            return value
        } catch {
            if sqlite3_get_autocommit(handle) == 0 { try execute("ROLLBACK") }
            throw error
        }
    }

    @discardableResult
    public func run(_ sql: String, _ params: [SQLValue] = []) throws -> Int {
        lock.lock()
        defer { lock.unlock() }
        let statement = try prepare(sql, params)
        defer { sqlite3_finalize(statement) }
        let result = sqlite3_step(statement)
        guard result == SQLITE_DONE else {
            throw DatabaseError.step(String(cString: sqlite3_errmsg(handle)), sql: sql)
        }
        return Int(sqlite3_changes(handle))
    }

    public func query(_ sql: String, _ params: [SQLValue] = []) throws -> [Row] {
        lock.lock()
        defer { lock.unlock() }
        let statement = try prepare(sql, params)
        defer { sqlite3_finalize(statement) }

        var rows: [Row] = []
        while true {
            switch sqlite3_step(statement) {
            case SQLITE_DONE: return rows
            case SQLITE_ROW: break
            default: throw DatabaseError.step(String(cString: sqlite3_errmsg(handle)), sql: sql)
            }
            var values: [String: SQLValue] = [:]
            for column in 0..<sqlite3_column_count(statement) {
                let name = String(cString: sqlite3_column_name(statement, column))
                switch sqlite3_column_type(statement, column) {
                case SQLITE_NULL:
                    values[name] = .null
                case SQLITE_INTEGER:
                    values[name] = .int(Int(sqlite3_column_int64(statement, column)))
                default:
                    if let text = sqlite3_column_text(statement, column) {
                        let bytes = UnsafeBufferPointer(
                            start: text, count: Int(sqlite3_column_bytes(statement, column)))
                        values[name] = .text(String(decoding: bytes, as: UTF8.self))
                    } else {
                        values[name] = .null
                    }
                }
            }
            rows.append(Row(values: values))
        }
    }

    private func prepare(_ sql: String, _ params: [SQLValue]) throws -> OpaquePointer {
        var statement: OpaquePointer?
        guard sqlite3_prepare_v2(handle, sql, -1, &statement, nil) == SQLITE_OK, let statement else {
            throw DatabaseError.prepare(String(cString: sqlite3_errmsg(handle)), sql: sql)
        }
        let count = sqlite3_bind_parameter_count(statement)
        guard params.count == count else {
            sqlite3_finalize(statement)
            throw DatabaseError.bind("Expected \(count) parameters, received \(params.count)", sql: sql)
        }
        for (index, param) in params.enumerated() {
            let position = Int32(index + 1)
            let result =
                switch param {
                case .text(let s):
                    sqlite3_bind_text64(
                        statement, position, s, UInt64(s.utf8.count), sqliteTransient, UInt8(SQLITE_UTF8))
                case .int(let i): sqlite3_bind_int64(statement, position, Int64(i))
                case .null: sqlite3_bind_null(statement, position)
                }
            guard result == SQLITE_OK else {
                let message = String(cString: sqlite3_errmsg(handle))
                sqlite3_finalize(statement)
                throw DatabaseError.bind(message, sql: sql)
            }
        }
        return statement
    }

    /// Stable on-disk schema, compatible with existing meeting workspaces.
    static let schemaSQL = """
        CREATE TABLE IF NOT EXISTS meeting_runs (
          id TEXT PRIMARY KEY,
          template_id TEXT NOT NULL,
          template_hash TEXT NOT NULL,
          started_at TEXT NOT NULL,
          duration_minutes INTEGER NOT NULL,
          active_path TEXT,
          completed_at TEXT,
          created_at TEXT NOT NULL DEFAULT (datetime('now')),
          updated_at TEXT NOT NULL DEFAULT (datetime('now'))
        );

        -- Remember the latest instance even when deletion makes the slot empty.
        -- Older unfinished rows must never become current again.
        CREATE TABLE IF NOT EXISTS session_state (
          singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
          latest_run_id TEXT REFERENCES meeting_runs(id) ON DELETE SET NULL
        );
        INSERT OR IGNORE INTO session_state (singleton, latest_run_id)
          VALUES (1, (SELECT id FROM meeting_runs ORDER BY rowid DESC LIMIT 1));
        CREATE TRIGGER IF NOT EXISTS remember_new_instance AFTER INSERT ON meeting_runs
        BEGIN
          UPDATE session_state SET latest_run_id = NEW.id WHERE singleton = 1;
        END;

        CREATE TABLE IF NOT EXISTS timing_events (
          id TEXT PRIMARY KEY,
          run_id TEXT NOT NULL REFERENCES meeting_runs(id),
          path TEXT NOT NULL,
          event_type TEXT NOT NULL CHECK(event_type IN ('activated','deactivated','completed','uncompleted')),
          timestamp TEXT NOT NULL,
          created_at TEXT NOT NULL DEFAULT (datetime('now'))
        );

        CREATE INDEX IF NOT EXISTS idx_timing_events_run ON timing_events(run_id);
        CREATE INDEX IF NOT EXISTS idx_timing_events_path ON timing_events(run_id, path);

        CREATE TABLE IF NOT EXISTS run_notes (
          id TEXT PRIMARY KEY,
          run_id TEXT NOT NULL REFERENCES meeting_runs(id),
          path TEXT,
          kind TEXT NOT NULL CHECK(kind IN ('item','meeting','spin-off')),
          body TEXT NOT NULL DEFAULT '',
          created_at TEXT NOT NULL DEFAULT (datetime('now')),
          updated_at TEXT NOT NULL DEFAULT (datetime('now'))
        );

        CREATE INDEX IF NOT EXISTS idx_run_notes_run ON run_notes(run_id);

        CREATE TABLE IF NOT EXISTS run_roll_call (
          run_id TEXT PRIMARY KEY REFERENCES meeting_runs(id),
          data TEXT NOT NULL
        );

        CREATE TABLE IF NOT EXISTS run_ratings (
          run_id TEXT NOT NULL REFERENCES meeting_runs(id),
          path TEXT NOT NULL,
          participant TEXT NOT NULL,
          score INTEGER NOT NULL CHECK(score BETWEEN 1 AND 10),
          PRIMARY KEY (run_id, path, participant)
        );

        CREATE TABLE IF NOT EXISTS template_snapshots (
          hash TEXT PRIMARY KEY,
          template_id TEXT NOT NULL,
          content TEXT NOT NULL,
          saved_at TEXT NOT NULL DEFAULT (datetime('now'))
        );

        CREATE TABLE IF NOT EXISTS sync_outbox (
          id TEXT PRIMARY KEY,
          seq INTEGER NOT NULL,
          run_id TEXT,
          operation_type TEXT NOT NULL,
          payload TEXT NOT NULL,
          created_at TEXT NOT NULL,
          attempts INTEGER NOT NULL DEFAULT 0,
          last_error TEXT,
          synced_at TEXT
        );

        CREATE INDEX IF NOT EXISTS idx_sync_outbox_pending ON sync_outbox(synced_at, seq);

        CREATE TABLE IF NOT EXISTS sync_state (
          key TEXT PRIMARY KEY,
          value TEXT NOT NULL
        );

        CREATE TABLE IF NOT EXISTS sync_revisions (
          scope TEXT NOT NULL,
          item_key TEXT NOT NULL,
          revision INTEGER NOT NULL,
          PRIMARY KEY (scope, item_key)
        );
        """
}
