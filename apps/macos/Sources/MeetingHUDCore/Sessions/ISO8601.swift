import Foundation

/// Stored timestamps use UTC, milliseconds and a trailing `Z`, preserving
/// compatibility with all existing meeting records.
public enum ISO8601 {
    private static let writer: DateFormatter = {
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.timeZone = TimeZone(identifier: "UTC")
        f.dateFormat = "yyyy-MM-dd'T'HH:mm:ss.SSS'Z'"
        return f
    }()

    private static let readers: [DateFormatter] = [
        "yyyy-MM-dd'T'HH:mm:ss.SSSZZZZZ",
        "yyyy-MM-dd'T'HH:mm:ssZZZZZ",
        "yyyy-MM-dd HH:mm:ss",
    ].map { format in
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.timeZone = TimeZone(identifier: "UTC")
        f.dateFormat = format
        return f
    }

    public static func string(from date: Date) -> String {
        writer.string(from: date)
    }

    public static func date(from string: String) -> Date? {
        for reader in readers {
            if let d = reader.date(from: string) { return d }
        }
        return nil
    }

    /// `20261030T090800` — the compact UTC stamp used in history filenames.
    public static func compact(_ date: Date) -> String {
        let iso = string(from: date)
        let stripped = iso.replacingOccurrences(of: "-", with: "")
            .replacingOccurrences(of: ":", with: "")
        return String(stripped.prefix(15))
    }
}
