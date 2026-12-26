//! Requests to end the process that must still let a screen save its work.
use std::io;
use std::sync::Arc;
use std::sync::atomic::AtomicBool;

/// A flag that turns true when the process is asked to stop or its terminal closes.
#[cfg(unix)]
pub fn stop_requested() -> io::Result<Arc<AtomicBool>> {
    use std::sync::atomic::Ordering;
    use tokio::signal::unix::{SignalKind, signal};

    let flag = Arc::new(AtomicBool::new(false));
    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()?;
    let (mut terminate, mut hang_up) = {
        let _guard = runtime.enter();
        (
            signal(SignalKind::terminate())?,
            signal(SignalKind::hangup())?,
        )
    };
    let seen = Arc::clone(&flag);
    std::thread::Builder::new()
        .name("done-when-signals".to_owned())
        .spawn(move || {
            runtime.block_on(async {
                tokio::select! {
                    _ = terminate.recv() => {}
                    _ = hang_up.recv() => {}
                }
            });
            seen.store(true, Ordering::Relaxed);
        })?;
    Ok(flag)
}

/// Windows has no such signals for a console program.
#[cfg(not(unix))]
pub fn stop_requested() -> io::Result<Arc<AtomicBool>> {
    Ok(Arc::new(AtomicBool::new(false)))
}
