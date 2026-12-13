//! `onProgress` for `up` (contract 1.1). The engine runs `up` on a thread
//! of its own (`ops::spawn`); each event is encoded there as JSON text and
//! queued to the JavaScript thread through a threadsafe function, so the
//! callback always runs on the JavaScript thread and the engine never
//! waits for it. Before the promise settles, the `up` thread waits until
//! every queued event has been delivered: the events of a run all arrive
//! before its result.
//!
//! The callback the native `up` takes must not throw (an exception from a
//! threadsafe function call is an uncaught exception): `index.js` wraps
//! the user's `onProgress` so that whatever it throws is ignored.

use std::sync::{Arc, Condvar, Mutex};
use std::time::Duration;

use napi::Status;
use napi::bindgen_prelude::{Function, Unknown};
use napi::threadsafe_function::{ThreadsafeFunction, ThreadsafeFunctionCallMode};
use peng_sqlite::Progress;

type Tsfn = ThreadsafeFunction<String, Unknown<'static>, String, Status, false>;

/// How often a wait for delivery re-checks that the JavaScript
/// environment is still there to deliver.
const DELIVERY_POLL: Duration = Duration::from_millis(50);

/// Delivers progress events to a JavaScript function.
pub(crate) struct Sink {
    tsfn: Tsfn,
    /// Events queued and not yet delivered.
    pending: Arc<(Mutex<usize>, Condvar)>,
}

impl std::fmt::Debug for Sink {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Sink").finish_non_exhaustive()
    }
}

impl Sink {
    /// A sink calling `f` (on the JavaScript thread) with each event's JSON
    /// text.
    pub(crate) fn new(f: &Function<'_, String, Unknown<'static>>) -> napi::Result<Sink> {
        let tsfn = f
            .build_threadsafe_function::<String>()
            .callee_handled::<false>()
            .build()?;
        Ok(Sink {
            tsfn,
            pending: Arc::new((Mutex::new(0), Condvar::new())),
        })
    }

    /// Queues one event; never blocks.
    pub(crate) fn send(&self, p: Progress<'_>) {
        let Some(v) = peng_report::progress(&p) else {
            return;
        };
        let pending = Arc::clone(&self.pending);
        *lock(&self.pending.0) += 1;
        let status = self.tsfn.call_with_return_value(
            v.to_string(),
            ThreadsafeFunctionCallMode::NonBlocking,
            move |_, _| {
                done(&pending);
                Ok(())
            },
        );
        if status != Status::Ok {
            // Not queued (the environment is closing): nothing to wait for.
            done(&self.pending);
        }
    }

    /// Waits until every queued event has been delivered, or the
    /// environment that would deliver them has gone away.
    pub(crate) fn flush(&self) {
        let (count, cv) = &*self.pending;
        let mut n = lock(count);
        while *n > 0 && !self.tsfn.aborted() {
            n = cv
                .wait_timeout(n, DELIVERY_POLL)
                .unwrap_or_else(|e| e.into_inner())
                .0;
        }
    }
}

fn lock(m: &Mutex<usize>) -> std::sync::MutexGuard<'_, usize> {
    m.lock().unwrap_or_else(|e| e.into_inner())
}

fn done(pending: &(Mutex<usize>, Condvar)) {
    let mut n = lock(&pending.0);
    *n = n.saturating_sub(1);
    pending.1.notify_all();
}
