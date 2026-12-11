//! The cross-process lock (contract 5.8), as the Go engine's
//! `sqlite/lock.go` takes it with gofrs/flock.
//!
//! The lock is an OS file lock on a sidecar file next to the database's
//! real file, `<resolved database path>.peng-lock`: `flock(2)` exclusive
//! and non-blocking on Unix, `LockFileEx` exclusive on Windows. std's
//! `File::try_lock` does both; on Windows it locks the whole file from
//! byte 0, which overlaps gofrs/flock's one-byte lock at offset 0, so a Go
//! engine and this engine exclude each other. Like gofrs/flock, every
//! attempt opens the sidecar anew (creating it with mode 0600 if needed)
//! and closes it again when the lock is busy; attempts are retried every
//! 50 ms. The sidecar is never deleted: deleting it while another process
//! waits on it would let two processes lock different files.
//!
//! Planted fault `LockIgnoresSymlinks`: the sidecar is put next to the
//! path as given, without resolving symlinks.

use std::fs::{File, OpenOptions, TryLockError};
use std::io;
use std::path::{Component, Path, PathBuf};
use std::time::{Duration, Instant};

use peng_core::faults::Fault;
use peng_core::{Category, Error};

use crate::CancelToken;

/// Appended to the resolved database path to name the sidecar.
const LOCK_SUFFIX: &str = ".peng-lock";

/// How often a blocked attempt retries (Go `lockRetryDelay`).
const RETRY_DELAY: Duration = Duration::from_millis(50);

/// Bound on following a dangling symlink chain, as the OS does (ELOOP).
const MAX_SYMLINK_HOPS: usize = 40;

/// A held lock; released when dropped.
#[derive(Debug)]
pub(crate) struct LockGuard {
    #[allow(dead_code)]
    file: std::fs::File,
}

/// The sidecar path for a database path, after symlink resolution.
#[allow(dead_code)]
pub(crate) fn lock_path(db_path: &Path) -> PathBuf {
    let resolved = if peng_core::faults::active(Fault::LockIgnoresSymlinks) {
        db_path.to_path_buf()
    } else {
        resolve_db_path(db_path)
    };
    let mut s = resolved.into_os_string();
    s.push(LOCK_SUFFIX);
    PathBuf::from(s)
}

/// Blocks until the lock is held, `timeout` passes or `cancel` fires.
/// Errors are category `lock` with `path` (and `cancelled: true` when
/// cancelled), messages as contract section 6 (`peng/sqlite: ...`).
///
/// As Go's `TryLockContext`, the deadline and the token are checked
/// before every attempt, the first included: a zero timeout or a token
/// that already fired fails without trying.
#[allow(dead_code)]
pub(crate) fn acquire(
    db_path: &Path,
    timeout: Option<Duration>,
    cancel: Option<&CancelToken>,
) -> Result<LockGuard, Error> {
    let deadline = timeout.and_then(|t| Instant::now().checked_add(t));
    let path = lock_path(db_path);
    if let Some(dir) = path.parent() {
        // As Go: the path is the component os.MkdirAll reports
        // (contract 4), not the sidecar.
        mkdir_all(dir).map_err(|(component, e)| {
            lock_error(
                &component,
                format!(
                    "peng/sqlite: create lock directory: mkdir {}: {e}",
                    peng_core::go_path_string(&component)
                ),
                false,
            )
        })?;
    }
    loop {
        if cancel.is_some_and(CancelToken::is_cancelled) {
            return Err(wait_error(&path, true));
        }
        let now = Instant::now();
        if deadline.is_some_and(|d| now >= d) {
            return Err(wait_error(&path, false));
        }
        if let Some(file) = try_once(&path)? {
            return Ok(LockGuard { file });
        }
        let delay = deadline.map_or(RETRY_DELAY, |d| {
            RETRY_DELAY.min(d.saturating_duration_since(Instant::now()))
        });
        std::thread::sleep(delay);
    }
}

/// One attempt: opens (creating if needed) the sidecar and tries the
/// exclusive lock. `None` when another handle holds it.
fn try_once(sidecar: &Path) -> Result<Option<File>, Error> {
    let file = open_sidecar(sidecar).map_err(|e| {
        lock_error(
            sidecar,
            format!(
                "peng/sqlite: lock {}: open {}: {e}",
                peng_core::go_path_string(sidecar),
                peng_core::go_path_string(sidecar)
            ),
            false,
        )
    })?;
    match file.try_lock() {
        Ok(()) => Ok(Some(file)),
        Err(TryLockError::WouldBlock) => Ok(None),
        Err(TryLockError::Error(e)) => Err(lock_error(
            sidecar,
            format!(
                "peng/sqlite: lock {}: {e}",
                peng_core::go_path_string(sidecar)
            ),
            false,
        )),
    }
}

/// Opens the sidecar as gofrs/flock does (`O_CREATE|O_RDONLY`, 0600):
/// read-only when it exists, so a sidecar this process may only read
/// still locks; created otherwise. std cannot create a file without
/// write access, hence the two steps.
fn open_sidecar(sidecar: &Path) -> io::Result<File> {
    match File::open(sidecar) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => {
            let mut opts = OpenOptions::new();
            opts.write(true).create(true);
            #[cfg(unix)]
            {
                use std::os::unix::fs::OpenOptionsExt;
                opts.mode(0o600);
            }
            opts.open(sidecar)
        }
        r => r,
    }
}

/// Go `os.MkdirAll(dir, 0o755)`. On failure, the component that failed
/// (what Go's `*PathError` names) and the error: a component that exists
/// and is not a directory is `not a directory` (a file, or a symlink to
/// one, anywhere in the chain); otherwise the parent is made first, then
/// the directory, where a failure is forgiven if a directory exists after
/// all (made concurrently). The empty path is Go's `.`, which exists.
fn mkdir_all(dir: &Path) -> Result<(), (PathBuf, io::Error)> {
    if dir.as_os_str().is_empty() {
        return Ok(());
    }
    if let Ok(meta) = std::fs::metadata(dir) {
        if meta.is_dir() {
            return Ok(());
        }
        return Err((dir.to_path_buf(), io::ErrorKind::NotADirectory.into()));
    }
    if let Some(parent) = dir.parent() {
        mkdir_all(parent)?;
    }
    #[cfg(unix)]
    let b = {
        use std::os::unix::fs::DirBuilderExt;
        let mut b = std::fs::DirBuilder::new();
        b.mode(0o755);
        b
    };
    #[cfg(not(unix))]
    let b = std::fs::DirBuilder::new();
    b.create(dir).or_else(|e| {
        if std::fs::symlink_metadata(dir).is_ok_and(|m| m.is_dir()) {
            Ok(())
        } else {
            Err((dir.to_path_buf(), e))
        }
    })
}

fn wait_error(sidecar: &Path, cancelled: bool) -> Error {
    let why = if cancelled {
        "context canceled"
    } else {
        "context deadline exceeded"
    };
    lock_error(
        sidecar,
        format!(
            "peng/sqlite: waiting for lock {}: {why}",
            peng_core::go_path_string(sidecar)
        ),
        cancelled,
    )
}

fn lock_error(sidecar: &Path, message: String, cancelled: bool) -> Error {
    let path = peng_core::go_path_string(sidecar);
    Error::new(Category::Lock, message).with(|f| {
        f.path = Some(path);
        f.cancelled = Some(cancelled);
    })
}

/// Go `resolveDBPath`: the database file's canonical path, symlinks
/// resolved in the file name as well as in its directories. A dangling
/// symlink chain is followed by hand (relative targets joined to the
/// link's directory), so the lock taken while creating the database is
/// the one later opens share. Failing that, only the directory is
/// resolved; failing that, the cleaned path is returned unchanged.
///
/// The engine passes absolute paths (normalized DSNs are). A relative
/// path resolves to an absolute one here, where Go keeps it relative;
/// both name the same file.
fn resolve_db_path(db_path: &Path) -> PathBuf {
    let mut p = clean(db_path);
    for _ in 0..MAX_SYMLINK_HOPS {
        if let Ok(real) = canonical(&p) {
            return real;
        }
        // Not resolvable: follow a dangling symlink by hand. read_link
        // fails when p is not a symlink, as Go's Lstat check does.
        let Ok(target) = std::fs::read_link(&p) else {
            break;
        };
        let dir = p.parent().unwrap_or(Path::new(""));
        p = clean(&dir.join(target));
    }
    // The file does not exist: resolve its directory.
    if let (Some(dir), Some(name)) = (p.parent(), p.file_name())
        && let Ok(real) = canonical(dir)
    {
        return real.join(name);
    }
    p
}

/// Go `filepath.EvalSymlinks` on an existing path.
fn canonical(p: &Path) -> io::Result<PathBuf> {
    std::fs::canonicalize(p).map(strip_verbatim)
}

/// Windows `canonicalize` returns verbatim paths (`\\?\C:\x`,
/// `\\?\UNC\server\share\x`); Go's `EvalSymlinks` returns `C:\x` and
/// `\\server\share\x`. Other paths are returned as they are, so this is
/// the identity on Unix.
fn strip_verbatim(p: PathBuf) -> PathBuf {
    let Some(rest) = p.to_str().and_then(|s| s.strip_prefix(r"\\?\")) else {
        return p;
    };
    if let Some(unc) = rest.strip_prefix(r"UNC\") {
        return PathBuf::from(format!(r"\\{unc}"));
    }
    if rest.as_bytes().get(1) == Some(&b':') {
        return PathBuf::from(rest);
    }
    p
}

/// Go `filepath.Clean`, lexically: drops `.` and repeated separators,
/// removes `name/..` pairs and `..` right after the root; a leading `..`
/// of a relative path is kept.
fn clean(p: &Path) -> PathBuf {
    let mut out: Vec<Component<'_>> = Vec::new();
    for c in p.components() {
        match c {
            Component::CurDir => {}
            Component::ParentDir => match out.last() {
                Some(Component::Normal(_)) => {
                    out.pop();
                }
                Some(Component::RootDir) => {}
                _ => out.push(c),
            },
            _ => out.push(c),
        }
    }
    out.iter().collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{BufRead, BufReader, Write};
    use std::process::{Child, Command, Stdio};
    use std::sync::mpsc;

    /// Set in a re-executed copy of this test binary: the database path
    /// whose lock `lock_child_holder` serves.
    const CHILD_ENV: &str = "PENG_SQLITE_LOCK_CHILD_DB";
    /// Prefix of the child's protocol lines (libtest writes to stdout too).
    const CHILD_PREFIX: &str = "lock-child: ";
    const ITERATIONS: usize = 200;
    /// Generous: a freshly built binary may stall at launch on macOS.
    const PROCESS_TIMEOUT: Duration = Duration::from_secs(240);
    /// Bound on taking a lock nobody holds (it is taken at once): short,
    /// so that a lock never taken fails fast instead of timing out.
    const FREE_WITHIN: Duration = Duration::from_secs(5);

    /// Serializes the lock tests when they share a process (`cargo test`;
    /// nextest runs each in its own). A process spawned by one test while
    /// another drops a lock inherits the lock's descriptor until it execs
    /// (`O_CLOEXEC` closes it only then), so the lock would briefly stay held.
    fn serial() -> std::sync::MutexGuard<'static, ()> {
        static SERIAL: std::sync::Mutex<()> = std::sync::Mutex::new(());
        SERIAL
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// `acquire` with no timeout and no token, bounded here so that a lock
    /// that is never taken fails the test instead of hanging it.
    fn acquire_forever(db: &Path) -> Result<LockGuard, Error> {
        let (tx, rx) = mpsc::channel();
        let db = db.to_path_buf();
        std::thread::spawn(move || tx.send(acquire(&db, None, None)));
        rx.recv_timeout(FREE_WITHIN)
            .expect("acquire with no timeout did not return in time")
    }

    fn tempdir() -> tempfile::TempDir {
        tempfile::tempdir().expect("tempdir")
    }

    /// The canonical form of an existing directory, as resolution gives it.
    fn real(p: &Path) -> PathBuf {
        canonical(p).expect("canonicalize")
    }

    fn busy(sidecar: &Path) -> bool {
        try_once(sidecar).expect("try").is_none()
    }

    // ---- the child holder ----------------------------------------------

    /// Run normally, checks that two handles in one process exclude each
    /// other (the lock is per open file, not per process). With
    /// `CHILD_ENV` set it is the holder process of
    /// `lock_cross_process_exclusion`: it reads commands from stdin and
    /// answers on stdout until stdin closes.
    #[test]
    fn lock_child_holder() {
        let _serial = serial();
        match std::env::var_os(CHILD_ENV) {
            Some(db) => serve_child(Path::new(&db)),
            None => {
                let dir = tempdir();
                let db = dir.path().join("app.db");
                let g = acquire(&db, Some(FREE_WITHIN), None).expect("acquire");
                assert!(busy(&lock_path(&db)), "a second handle took a held lock");
                drop(g);
                assert!(!busy(&lock_path(&db)), "lock not released on drop");
            }
        }
    }

    fn serve_child(db: &Path) {
        let sidecar = lock_path(db);
        let mut held: Option<LockGuard> = None;
        let mut out = io::stdout();
        for line in io::stdin().lock().lines() {
            let reply = match line.expect("stdin").as_str() {
                "hold" => {
                    held = Some(acquire(db, Some(FREE_WITHIN), None).expect("hold"));
                    "held"
                }
                "release" => {
                    held = None;
                    "released"
                }
                "try" => match try_once(&sidecar).expect("try") {
                    Some(_) => "locked",
                    None => "busy",
                },
                other => panic!("child: unknown command {other:?}"),
            };
            writeln!(out, "{CHILD_PREFIX}{reply}").expect("stdout");
            out.flush().expect("flush");
        }
        drop(held);
    }

    struct ChildHolder {
        child: Child,
        replies: mpsc::Receiver<String>,
    }

    impl ChildHolder {
        fn spawn(db: &Path) -> ChildHolder {
            let mut child = Command::new(std::env::current_exe().expect("current_exe"))
                .args(["--exact", "lock::tests::lock_child_holder", "--nocapture"])
                .args(["--test-threads", "1"])
                .env(CHILD_ENV, db)
                .stdin(Stdio::piped())
                .stdout(Stdio::piped())
                .stderr(Stdio::inherit())
                .spawn()
                .expect("spawn child");
            let stdout = child.stdout.take().expect("child stdout");
            let (tx, replies) = mpsc::channel();
            std::thread::spawn(move || {
                for line in BufReader::new(stdout).lines() {
                    let Ok(line) = line else { break };
                    // The first reply shares a line with libtest's "test ... ".
                    if let Some((_, reply)) = line.split_once(CHILD_PREFIX)
                        && tx.send(reply.to_owned()).is_err()
                    {
                        break;
                    }
                }
            });
            ChildHolder { child, replies }
        }

        fn ask(&mut self, cmd: &str) -> String {
            let stdin = self.child.stdin.as_mut().expect("child stdin");
            writeln!(stdin, "{cmd}").expect("write to child");
            stdin.flush().expect("flush child");
            self.replies
                .recv_timeout(PROCESS_TIMEOUT)
                .unwrap_or_else(|e| panic!("child did not answer {cmd:?}: {e}"))
        }

        fn finish(mut self) {
            drop(self.child.stdin.take());
            let status = self.child.wait().expect("wait child");
            assert!(status.success(), "child exited with {status}");
        }
    }

    #[test]
    fn lock_cross_process_exclusion() {
        let _serial = serial();
        let dir = tempdir();
        let db = dir.path().join("app.db");
        let sidecar = lock_path(&db);
        let mut child = ChildHolder::spawn(&db);
        for i in 0..ITERATIONS {
            // The child holds: this process can neither try nor wait.
            assert_eq!(child.ask("hold"), "held", "iteration {i}");
            assert!(busy(&sidecar), "iteration {i}: took a lock the child holds");
            if i % 50 == 0 {
                let err = acquire(&db, Some(Duration::from_millis(100)), None)
                    .expect_err("acquired a lock the child holds");
                assert_eq!(err.category, Category::Lock);
                assert_eq!(err.fields.cancelled, Some(false));
            }
            // Released: this process takes it at once.
            assert_eq!(child.ask("release"), "released", "iteration {i}");
            let mine = try_once(&sidecar)
                .expect("try")
                .unwrap_or_else(|| panic!("iteration {i}: lock still busy after release"));
            // This process holds: the child cannot take it.
            assert_eq!(child.ask("try"), "busy", "iteration {i}");
            drop(mine);
            assert_eq!(child.ask("try"), "locked", "iteration {i}");
        }
        // A waiter blocked on the lock gets it once the holder releases.
        assert_eq!(child.ask("hold"), "held");
        let waiter = std::thread::spawn({
            let db = db.clone();
            move || acquire(&db, Some(FREE_WITHIN), None).map(|_| ())
        });
        std::thread::sleep(Duration::from_millis(200));
        assert!(
            !waiter.is_finished(),
            "waiter returned while the child held the lock"
        );
        assert_eq!(child.ask("release"), "released");
        waiter.join().expect("waiter").expect("waiter acquire");
        child.finish();
    }

    // ---- Go interop ----------------------------------------------------

    /// The peng repository: an ancestor of this crate or, when the crate
    /// was copied out of it (cargo-mutants copies only `rs/`), of the
    /// directory the tests were started from (`PWD`).
    fn repo_root() -> PathBuf {
        let probe = Path::new("internal/tools/lockprobe/main.go");
        let pwd = std::env::var_os("PWD").map(PathBuf::from);
        Path::new(env!("CARGO_MANIFEST_DIR"))
            .ancestors()
            .chain(pwd.iter().flat_map(|p| p.ancestors()))
            .find(|d| d.join(probe).is_file())
            .unwrap_or_else(|| {
                panic!(
                    "no ancestor of the crate or of PWD holds {}",
                    probe.display()
                )
            })
            .to_path_buf()
    }

    /// Builds the Go holder (`internal/tools/lockprobe`, gofrs/flock as the
    /// Go engine uses it). Fails, never skips, without Go.
    fn build_lockprobe(dir: &Path) -> PathBuf {
        let repo = repo_root();
        let out = dir.join(format!("lockprobe{}", std::env::consts::EXE_SUFFIX));
        let status = Command::new("go")
            .arg("build")
            .arg("-o")
            .arg(&out)
            .arg("./internal/tools/lockprobe")
            .current_dir(&repo)
            .status()
            .unwrap_or_else(|e| panic!("go is required for this test: {e}"));
        assert!(status.success(), "go build lockprobe: {status}");
        out
    }

    fn go_try(probe: &Path, sidecar: &Path) -> String {
        let out = Command::new(probe)
            .arg(sidecar)
            .arg("try")
            .stderr(Stdio::inherit())
            .output()
            .expect("run lockprobe try");
        assert!(out.status.success(), "lockprobe try: {}", out.status);
        String::from_utf8(out.stdout)
            .expect("utf-8")
            .trim()
            .to_owned()
    }

    #[test]
    fn lock_interops_with_go_holder() {
        let _serial = serial();
        let dir = tempdir();
        let probe = build_lockprobe(dir.path());
        let db = dir.path().join("data").join("app.db");
        let sidecar = lock_path(&db);
        // Two Go processes per iteration: `try` while Rust holds, then
        // `hold-ms`, whose "held" shows Go took the lock Rust released.
        let mut held = acquire_forever(&db).expect("first acquire");
        for i in 0..ITERATIONS {
            // Rust holds, Go tries.
            assert_eq!(go_try(&probe, &sidecar), "busy", "iteration {i}");
            drop(held);
            // Go takes the released lock and holds it; Rust tries.
            let mut go = Command::new(&probe)
                .arg(&sidecar)
                .args(["hold-ms", "600000"])
                .stdout(Stdio::piped())
                .stderr(Stdio::inherit())
                .spawn()
                .expect("spawn lockprobe hold");
            let stdout = go.stdout.take().expect("stdout");
            let (tx, rx) = mpsc::channel();
            std::thread::spawn(move || {
                let mut line = String::new();
                let _ = BufReader::new(stdout).read_line(&mut line);
                let _ = tx.send(line);
            });
            let line = rx
                .recv_timeout(PROCESS_TIMEOUT)
                .unwrap_or_else(|e| panic!("iteration {i}: Go never took the released lock: {e}"));
            assert_eq!(line.trim(), "held", "iteration {i}");
            assert!(busy(&sidecar), "iteration {i}: Rust took a lock Go holds");
            if i % 50 == 0 {
                let err = acquire(&db, Some(Duration::from_millis(100)), None)
                    .expect_err("acquired a lock Go holds");
                assert_eq!(err.fields.cancelled, Some(false));
            }
            go.kill().expect("kill lockprobe");
            go.wait().expect("wait lockprobe");
            // The OS released Go's lock with its process (asynchronously
            // on Windows, hence a wait rather than one try).
            held = acquire(&db, Some(FREE_WITHIN), None)
                .unwrap_or_else(|e| panic!("iteration {i}: after Go exited: {e}"));
        }
        drop(held);
        assert_eq!(go_try(&probe, &sidecar), "locked");
    }

    // ---- path resolution -----------------------------------------------

    #[test]
    fn lock_follows_symlinks() {
        let _serial = serial();
        let dir = tempdir();
        let root = real(dir.path());
        let data = root.join("data");
        std::fs::create_dir(&data).expect("mkdir");
        let want = data.join("app.db.peng-lock");

        // No symlinks: the existing database, and one not created yet,
        // both get the sidecar next to them.
        std::fs::write(data.join("app.db"), b"").expect("write db");
        assert_eq!(lock_path(&data.join("app.db")), want);
        assert_eq!(
            lock_path(&data.join("new.db")),
            data.join("new.db.peng-lock")
        );
        // Lexically cleaned first.
        assert_eq!(lock_path(&data.join("./x/../app.db")), want);
        // A directory that does not exist: the path unchanged.
        let missing = root.join("missing").join("deep").join("app.db");
        assert_eq!(
            lock_path(&missing),
            root.join("missing/deep/app.db.peng-lock")
        );

        #[cfg(unix)]
        {
            use std::os::unix::fs::symlink;
            // A symlinked file, a symlinked directory, and a relative
            // link through both: every path takes the same lock.
            symlink(data.join("app.db"), root.join("link.db")).expect("symlink");
            symlink(&data, root.join("linkdir")).expect("symlink");
            symlink("linkdir/app.db", root.join("rel.db")).expect("symlink");
            assert_eq!(lock_path(&root.join("link.db")), want);
            assert_eq!(lock_path(&root.join("linkdir/app.db")), want);
            assert_eq!(lock_path(&root.join("rel.db")), want);
            // A database not created yet in a symlinked directory.
            assert_eq!(
                lock_path(&root.join("linkdir/new.db")),
                data.join("new.db.peng-lock")
            );
            // `..` is lexical, applied before resolution (Go Clean).
            assert_eq!(
                lock_path(&root.join("linkdir/../link.db")),
                want,
                "linkdir/.. is the root, lexically"
            );
            let held = acquire_forever(&root.join("link.db")).expect("acquire");
            assert!(busy(&lock_path(&root.join("linkdir/app.db"))));
            assert!(busy(&want));
            drop(held);
            assert!(!busy(&want));
        }
    }

    #[test]
    fn lock_follows_dangling_symlink_chain() {
        let _serial = serial();
        let dir = tempdir();
        let root = real(dir.path());
        let data = root.join("data");
        std::fs::create_dir(&data).expect("mkdir");
        let want = data.join("target.db.peng-lock");
        // Without symlinks, a database that does not exist yet.
        assert_eq!(lock_path(&data.join("target.db")), want);

        #[cfg(unix)]
        {
            use std::os::unix::fs::symlink;
            let links = root.join("links");
            std::fs::create_dir(&links).expect("mkdir");
            // links/a -> b (relative) -> ../data/target.db (relative,
            // joined to the link's directory) -> nothing yet.
            symlink("../data/target.db", links.join("b")).expect("symlink");
            symlink("b", links.join("a")).expect("symlink");
            symlink(links.join("a"), root.join("abs")).expect("symlink");
            assert_eq!(lock_path(&links.join("a")), want);
            assert_eq!(lock_path(&root.join("abs")), want);
            // Taken through the chain, it excludes the direct path.
            let held = acquire_forever(&links.join("a")).expect("acquire");
            assert!(busy(&want));
            assert!(
                !data.join("target.db").exists(),
                "the lock created the database"
            );
            drop(held);

            // Exactly 40 hops reach the target; 41 stop at the 41st link,
            // whose directory is resolved.
            let chain = root.join("chain");
            std::fs::create_dir(&chain).expect("mkdir");
            symlink(data.join("target.db"), chain.join("l0")).expect("symlink");
            for i in 1..=MAX_SYMLINK_HOPS {
                symlink(format!("l{}", i - 1), chain.join(format!("l{i}"))).expect("symlink");
            }
            assert_eq!(lock_path(&chain.join("l39")), want);
            assert_eq!(
                lock_path(&chain.join("l40")),
                chain.join("l0.peng-lock"),
                "41 hops: stops at l0"
            );

            // A loop never resolves: after 40 hops the directory is.
            symlink("y", links.join("x")).expect("symlink");
            symlink("x", links.join("y")).expect("symlink");
            assert_eq!(lock_path(&links.join("x")), links.join("x.peng-lock"));

            // A dangling link in a directory that does not exist yet.
            symlink(root.join("nodir/sub/t.db"), links.join("far")).expect("symlink");
            assert_eq!(
                lock_path(&links.join("far")),
                root.join("nodir/sub/t.db.peng-lock")
            );
        }
    }

    #[test]
    fn clean_is_go_filepath_clean() {
        let c = |s: &str| clean(Path::new(s));
        assert_eq!(c("/a/b/../c"), PathBuf::from("/a/c"));
        assert_eq!(c("/a/./b//c/"), PathBuf::from("/a/b/c"));
        assert_eq!(c("/../a"), PathBuf::from("/a"));
        assert_eq!(c("/a/../../b"), PathBuf::from("/b"));
        assert_eq!(c("../a/../b"), PathBuf::from("../b"));
        assert_eq!(c("a/../../b"), PathBuf::from("../b"));
        assert_eq!(c("../../a"), PathBuf::from("../../a"));
        assert_eq!(c("./a"), PathBuf::from("a"));
        assert_eq!(c("./../a"), PathBuf::from("../a"));
    }

    #[test]
    fn verbatim_prefixes_are_stripped() {
        let s = |p: &str| strip_verbatim(PathBuf::from(p));
        assert_eq!(s(r"\\?\C:\x\app.db"), PathBuf::from(r"C:\x\app.db"));
        assert_eq!(
            s(r"\\?\UNC\server\share\app.db"),
            PathBuf::from(r"\\server\share\app.db")
        );
        // Other verbatim forms and ordinary paths are kept.
        assert_eq!(
            s(r"\\?\Volume{1}\app.db"),
            PathBuf::from(r"\\?\Volume{1}\app.db")
        );
        assert_eq!(s("/tmp/app.db"), PathBuf::from("/tmp/app.db"));
        assert_eq!(s(r"C:\x"), PathBuf::from(r"C:\x"));
    }

    // ---- waiting -------------------------------------------------------

    #[test]
    fn lock_timeout() {
        let _serial = serial();
        let dir = tempdir();
        let db = dir.path().join("app.db");
        let sidecar = lock_path(&db);
        let want = format!(
            "peng/sqlite: waiting for lock {}: context deadline exceeded",
            sidecar.display()
        );

        // As Go's context: an expired timeout fails without trying, even
        // when the lock is free.
        let err = acquire(&db, Some(Duration::ZERO), None).expect_err("zero timeout");
        assert_eq!(err.message, want);

        let held = acquire_forever(&db).expect("acquire");
        let start = Instant::now();
        let err = acquire(&db, Some(Duration::from_millis(300)), None).expect_err("timed out");
        let waited = start.elapsed();
        assert_eq!(err.category, Category::Lock);
        assert_eq!(err.message, want);
        assert_eq!(
            err.fields.path.as_deref(),
            Some(&*sidecar.to_string_lossy())
        );
        assert_eq!(err.fields.cancelled, Some(false));
        assert!(
            waited >= Duration::from_millis(300),
            "gave up early: {waited:?}"
        );
        assert!(waited < Duration::from_secs(2), "overshot: {waited:?}");

        // A timeout shorter than the retry delay ends on time.
        let start = Instant::now();
        acquire(&db, Some(Duration::from_millis(10)), None).expect_err("timed out");
        assert!(
            start.elapsed() < RETRY_DELAY,
            "slept a whole retry: {:?}",
            start.elapsed()
        );

        // Released during the wait: taken within about one retry.
        let start = Instant::now();
        let releaser = std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(200));
            drop(held);
        });
        let got = acquire(&db, Some(FREE_WITHIN), None).expect("acquire after release");
        let waited = start.elapsed();
        releaser.join().expect("releaser");
        assert!(
            waited >= Duration::from_millis(200),
            "took a held lock: {waited:?}"
        );
        assert!(
            waited < Duration::from_millis(900),
            "slow retry: {waited:?}"
        );
        drop(got);

        // A free lock is taken with a timeout too.
        drop(acquire(&db, Some(Duration::from_secs(1)), None).expect("free lock"));
    }

    #[test]
    fn lock_cancel() {
        let _serial = serial();
        let dir = tempdir();
        let db = dir.path().join("app.db");
        let sidecar = lock_path(&db);
        let want = format!(
            "peng/sqlite: waiting for lock {}: context canceled",
            sidecar.display()
        );

        // A token not cancelled does not stop anything.
        let token = CancelToken::new();
        drop(acquire(&db, Some(Duration::from_secs(1)), Some(&token)).expect("free lock"));

        let held = acquire_forever(&db).expect("acquire");
        let canceller = std::thread::spawn({
            let token = token.clone();
            move || {
                std::thread::sleep(Duration::from_millis(200));
                token.cancel();
            }
        });
        let start = Instant::now();
        let err = acquire(&db, None, Some(&token)).expect_err("cancelled");
        let waited = start.elapsed();
        canceller.join().expect("canceller");
        assert_eq!(err.category, Category::Lock);
        assert_eq!(err.message, want);
        assert_eq!(
            err.fields.path.as_deref(),
            Some(&*sidecar.to_string_lossy())
        );
        assert_eq!(err.fields.cancelled, Some(true));
        assert!(
            waited >= Duration::from_millis(200),
            "returned early: {waited:?}"
        );
        assert!(
            waited < Duration::from_secs(2),
            "missed the cancel: {waited:?}"
        );

        // Cancelled and timed out: cancellation is reported.
        let err = acquire(&db, Some(Duration::ZERO), Some(&token)).expect_err("cancelled");
        assert_eq!(err.fields.cancelled, Some(true));
        drop(held);
        // As Go's context: a token that already fired fails without
        // trying, even when the lock is free.
        let err = acquire(&db, None, Some(&token)).expect_err("cancelled");
        assert_eq!(err.message, want);
    }

    // ---- the sidecar ---------------------------------------------------

    #[test]
    fn lock_sidecar_never_deleted() {
        let _serial = serial();
        let dir = tempdir();
        let db = real(dir.path()).join("a").join("b").join("app.db");
        let sidecar = lock_path(&db);
        assert!(!sidecar.exists());

        let held = acquire_forever(&db).expect("acquire");
        assert!(sidecar.is_file(), "sidecar not created");
        assert!(!db.exists(), "taking the lock created the database");
        let err = acquire(&db, Some(Duration::from_millis(60)), None).expect_err("busy");
        assert_eq!(err.category, Category::Lock);
        drop(held);
        assert!(sidecar.is_file(), "sidecar removed on release");

        // An existing sidecar is reused, not truncated.
        std::fs::write(&sidecar, b"keep").expect("write");
        drop(acquire_forever(&db).expect("acquire"));
        assert_eq!(std::fs::read(&sidecar).expect("read"), b"keep");

        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let mode = |p: &Path| std::fs::metadata(p).expect("stat").permissions().mode() & 0o777;
            assert_eq!(mode(&sidecar), 0o600, "sidecar mode");
            for d in [
                db.parent().expect("dir"),
                db.parent().and_then(Path::parent).expect("dir"),
            ] {
                let m = mode(d);
                assert_eq!(m & !0o755, 0, "directory mode {m:o} beyond 0755");
                assert_eq!(m & 0o700, 0o700, "directory mode {m:o}");
            }
            // A sidecar this process may only read still locks (Go opens
            // it read-only).
            std::fs::set_permissions(&sidecar, std::fs::Permissions::from_mode(0o400))
                .expect("chmod");
            let held = acquire_forever(&db).expect("acquire read-only sidecar");
            assert!(busy(&sidecar));
            drop(held);
            assert_eq!(mode(&sidecar), 0o400, "sidecar mode changed");
            // One it cannot read fails with an I/O error (unless root),
            // even when it could write it: Go opens it read-only.
            std::fs::set_permissions(&sidecar, std::fs::Permissions::from_mode(0o200))
                .expect("chmod");
            if File::open(&sidecar).is_err() {
                let err = acquire_forever(&db).expect_err("unreadable sidecar");
                assert_eq!(err.category, Category::Lock);
                assert!(
                    err.message
                        .starts_with(&format!("peng/sqlite: lock {}: ", sidecar.display())),
                    "{}",
                    err.message
                );
                assert_eq!(
                    err.fields.path.as_deref(),
                    Some(&*sidecar.to_string_lossy())
                );
                assert_eq!(err.fields.cancelled, Some(false));
            }
            std::fs::set_permissions(&sidecar, std::fs::Permissions::from_mode(0o600))
                .expect("chmod");
        }
        assert!(sidecar.is_file(), "sidecar removed");
    }

    #[test]
    fn lock_directory_error() {
        let _serial = serial();
        let dir = tempdir();
        let file = dir.path().join("f");
        std::fs::write(&file, b"").expect("write");
        // As Go's os.MkdirAll, the error names the component that is not
        // a directory, not the sidecar.
        let check = |db: &Path, component: &Path, why: &str| {
            let err = acquire_forever(db).expect_err("mkdir through a file");
            assert_eq!(err.category, Category::Lock);
            assert_eq!(
                err.message,
                format!(
                    "peng/sqlite: create lock directory: mkdir {}: {why}",
                    component.display()
                )
            );
            assert_eq!(
                err.fields.path.as_deref(),
                Some(&*component.to_string_lossy())
            );
            assert_eq!(err.fields.cancelled, Some(false));
        };
        // The database's directory is a file (resolved, as it exists).
        check(&file.join("app.db"), &real(&file), "not a directory");
        // A file further up the chain (the path stays unresolved).
        check(&file.join("sub/deeper/app.db"), &file, "not a directory");
        assert!(file.is_file(), "the file was replaced");

        #[cfg(unix)]
        {
            // A dangling symlink in the chain: Mkdir fails with EEXIST and
            // Lstat finds no directory, so Mkdir's own error is reported.
            let root = real(dir.path());
            let link = root.join("dangling");
            std::os::unix::fs::symlink(root.join("nowhere"), &link).expect("symlink");
            let err = acquire_forever(&link.join("app.db")).expect_err("mkdir over a symlink");
            assert_eq!(err.fields.path.as_deref(), Some(&*link.to_string_lossy()));
            let prefix = format!(
                "peng/sqlite: create lock directory: mkdir {}: ",
                link.display()
            );
            assert!(err.message.starts_with(&prefix), "{}", err.message);
            assert!(!root.join("nowhere").exists(), "followed the dangling link");
        }
    }
}
