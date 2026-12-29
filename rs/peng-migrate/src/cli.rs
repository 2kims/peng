//! Owned by task R-cli.
//!
//! Contract sections 1 and 2: parse arguments, run the command through
//! `peng_sqlite::Migrator` / `peng_core`, encode with `peng_report`, and
//! return the JSON object with the exit status (0 ok, 1 failed, 2 usage).
//! Planted fault: `CliExitZeroOnFailure` returns 0 for a failed operation.
//! A stop signal (SIGINT, SIGTERM, SIGHUP, Ctrl-C) cancels the running operation through the
//! [`CancelToken`] `main` passes in, as the Go engine's context does.

use std::path::PathBuf;
use std::time::Duration;

use peng_core::faults::Fault;
use peng_core::{Category, Error};
use peng_sqlite::{
    Adopt, AdoptOutcome, CancelToken, DirSource, DownOutcome, MemorySource, Migrator, Options,
    OrderedSource, OutOfOrder, Policy, UpOutcome,
};
use serde_json::Value;

/// Exit status of a successful operation.
const EXIT_OK: i32 = 0;
/// Exit status of a failed operation (`"ok": false`).
const EXIT_FAILED: i32 = 1;
/// Exit status of a usage error.
const EXIT_USAGE: i32 = 2;

/// The flags a command accepts, and which of them are required.
struct Spec {
    name: &'static str,
    allowed: &'static [&'static str],
    required: &'static [&'static str],
}

const SPECS: &[Spec] = &[
    Spec {
        name: "up",
        allowed: &[
            "dsn",
            "dir",
            "stdin",
            "base-dir",
            "out-of-order",
            "lock-timeout-ms",
            "progress",
            "require-dir",
            "newer",
            "checksum-changed",
            "atomic",
            "dev",
            "require-order",
        ],
        required: &["dsn", "dir"],
    },
    Spec {
        name: "down",
        allowed: &[
            "dsn",
            "dir",
            "stdin",
            "base-dir",
            "lock-timeout-ms",
            "require-order",
        ],
        required: &["dsn", "dir"],
    },
    Spec {
        name: "adopt",
        allowed: &[
            "dsn",
            "dir",
            "stdin",
            "base-dir",
            "from-user-version",
            "through",
            "lock-timeout-ms",
        ],
        required: &["dsn", "dir"],
    },
    Spec {
        name: "status",
        allowed: &[
            "dsn",
            "dir",
            "stdin",
            "base-dir",
            "require-dir",
            "require-order",
        ],
        required: &["dsn", "dir"],
    },
    Spec {
        name: "drift",
        allowed: &[
            "dsn",
            "dir",
            "stdin",
            "base-dir",
            "exit-code",
            "require-order",
        ],
        required: &["dsn", "dir"],
    },
    Spec {
        name: "validate",
        allowed: &["label", "file"],
        required: &["label", "file"],
    },
    Spec {
        name: "normalize-dsn",
        allowed: &["dsn", "base-dir"],
        required: &["dsn"],
    },
    Spec {
        name: "version",
        allowed: &[],
        required: &[],
    },
];

/// Flags that take no value (switches): `--name` alone, never
/// `--name=value`, and the next argument is not consumed. A switch counts
/// only for a command whose spec allows it (contract 1).
const SWITCHES: &[&str] = &[
    "progress",
    "stdin",
    "from-user-version",
    "require-dir",
    "atomic",
    "exit-code",
    "dev",
    "require-order",
];

/// A usage error: the message of a `usage` category error.
#[derive(Debug, Clone, PartialEq, Eq)]
struct Usage(String);

/// Parsed flags: each name at most once, in the order given.
#[derive(Debug, Default)]
struct Flags(Vec<(&'static str, String)>);

impl Flags {
    fn get(&self, name: &str) -> Option<&str> {
        self.0
            .iter()
            .find(|(k, _)| *k == name)
            .map(|(_, v)| v.as_str())
    }

    /// A flag the spec marks required, so parsing already checked it.
    fn required(&self, name: &str) -> &str {
        self.get(name).unwrap_or_default()
    }
}

/// Runs one command line (`args` excludes the program name); `cancel`
/// cancels the operation when an interrupt arrives. Returns the JSON object
/// to print and the exit status.
pub(crate) fn run(args: &[String], cancel: Option<CancelToken>) -> (Value, i32) {
    let cmd = args.first().map(String::as_str).unwrap_or_default();
    let Some(spec) = SPECS.iter().find(|s| s.name == cmd) else {
        let msg = if cmd.is_empty() {
            "missing command; want one of up, down, adopt, status, drift, validate, normalize-dsn, version, vectors".to_owned()
        } else {
            format!("unknown command {cmd:?}")
        };
        return usage(cmd, msg);
    };
    let flags = match parse_flags(spec, &args[1..]) {
        Ok(f) => f,
        Err(Usage(msg)) => return usage(cmd, msg),
    };
    match execute(spec.name, &flags, cancel) {
        Ok(json) => {
            let code = exit_status(&json);
            (json, code)
        }
        Err(Usage(msg)) => usage(cmd, msg),
    }
}

fn usage(cmd: &str, msg: String) -> (Value, i32) {
    (
        peng_report::failure(cmd, &Error::new(Category::Usage, msg)),
        EXIT_USAGE,
    )
}

/// 0 when the operation succeeded, 1 when it failed, 2 when the engine
/// refused it as a usage error (`adopt`'s version checks).
fn exit_status(json: &Value) -> i32 {
    if peng_report::is_ok(json) {
        return EXIT_OK;
    }
    if json["error"]["category"] == "usage" {
        return EXIT_USAGE;
    }
    if peng_core::faults::active(Fault::CliExitZeroOnFailure) {
        return EXIT_OK;
    }
    EXIT_FAILED
}

/// Parses `--name value` and `--name=value` flags, in any order, each at
/// most once, then checks the required flags and the flag values.
fn parse_flags(spec: &Spec, args: &[String]) -> Result<Flags, Usage> {
    let mut flags = Flags::default();
    let mut it = args.iter();
    while let Some(arg) = it.next() {
        let Some(rest) = arg.strip_prefix("--") else {
            return Err(Usage(format!("unexpected argument {arg:?}")));
        };
        let switch = rest.split_once('=').map_or(rest, |(n, _)| n);
        if let Some(&known) = SWITCHES
            .iter()
            .find(|&&s| s == switch && spec.allowed.contains(&s))
        {
            if rest != known {
                return Err(Usage(format!("flag --{known} takes no value")));
            }
            if flags.get(known).is_some() {
                return Err(Usage(format!("flag --{known} given twice")));
            }
            flags.0.push((known, String::new()));
            continue;
        }
        let (name, value) = match rest.split_once('=') {
            Some((n, v)) => (n, v.to_owned()),
            None => match it.next() {
                Some(v) => (rest, v.clone()),
                None => return Err(Usage(format!("flag --{rest} needs a value"))),
            },
        };
        let Some(&known) = spec.allowed.iter().find(|&&a| a == name) else {
            return Err(Usage(format!(
                "unknown flag --{name} for command {}",
                spec.name
            )));
        };
        if flags.get(known).is_some() {
            return Err(Usage(format!("flag --{known} given twice")));
        }
        flags.0.push((known, value));
    }
    // Issue #17: --stdin stands in for --dir; give exactly one.
    if flags.get("dir").is_some() && flags.get("stdin").is_some() {
        return Err(Usage(
            "flags --dir and --stdin are exclusive: give exactly one".to_owned(),
        ));
    }
    // Contract 1: an empty --dir or --file is missing too; an empty --dsn
    // reaches the engine (dsn_invalid) and an empty --label is a label.
    let missing = |r: &&&str| match flags.get(r) {
        None if **r == "dir" && flags.get("stdin").is_some() => false,
        None => true,
        Some(v) => v.is_empty() && matches!(**r, "dir" | "file"),
    };
    if let Some(missing) = spec.required.iter().find(missing) {
        if *missing == "dir" && spec.allowed.contains(&"stdin") {
            return Err(Usage(
                "missing required flag: one of --dir or --stdin".to_owned(),
            ));
        }
        return Err(Usage(format!("missing required flag --{missing}")));
    }
    if let Some(v) = flags.get("out-of-order") {
        out_of_order(v)?;
    }
    if let Some(v) = flags.get("lock-timeout-ms") {
        lock_timeout(v)?;
    }
    for name in ["newer", "checksum-changed"] {
        if let Some(v) = flags.get(name) {
            policy(name, v)?;
        }
    }
    if spec.name == "adopt" {
        adopt_how(&flags)?;
    }
    Ok(flags)
}

fn policy(name: &str, v: &str) -> Result<Policy, Usage> {
    match v {
        "error" => Ok(Policy::Error),
        "warn" => Ok(Policy::Warn),
        _ => Err(Usage(format!("--{name} must be error or warn, not {v:?}"))),
    }
}

fn out_of_order(v: &str) -> Result<OutOfOrder, Usage> {
    match v {
        "error" => Ok(OutOfOrder::Error),
        "warn" => Ok(OutOfOrder::Warn),
        _ => Err(Usage(format!(
            "--out-of-order must be error or warn, not {v:?}"
        ))),
    }
}

fn lock_timeout(v: &str) -> Result<Duration, Usage> {
    let bad = || {
        Usage(format!(
            "--lock-timeout-ms must be a non-negative integer, not {v:?}"
        ))
    };
    if v.is_empty() || !v.bytes().all(|b| b.is_ascii_digit()) {
        return Err(bad());
    }
    v.parse::<u64>()
        .map(Duration::from_millis)
        .map_err(|_| bad())
}

/// What `adopt` records through: exactly one of `--from-user-version` and
/// `--through <version>`, a migration version (one or more ASCII digits).
fn adopt_how(flags: &Flags) -> Result<Adopt, Usage> {
    match (flags.get("from-user-version"), flags.get("through")) {
        (Some(_), Some(_)) => Err(Usage(
            "adopt: --from-user-version and --through cannot be used together".to_owned(),
        )),
        (None, None) => Err(Usage(
            "adopt: give --from-user-version or --through <version>".to_owned(),
        )),
        (Some(_), None) => Ok(Adopt::FromUserVersion),
        (None, Some(v)) => {
            if v.is_empty() || !v.bytes().all(|b| b.is_ascii_digit()) {
                return Err(Usage(format!(
                    "adopt: --through must be a migration version (one or more ASCII digits), not {v:?}"
                )));
            }
            Ok(Adopt::Through(v.to_owned()))
        }
    }
}

/// The migrator options from the flags (already checked by `parse_flags`).
fn options(flags: &Flags, cancel: Option<CancelToken>) -> Result<Options, Usage> {
    Ok(Options {
        out_of_order: flags
            .get("out-of-order")
            .map(out_of_order)
            .transpose()?
            .unwrap_or_default(),
        lock_timeout: flags.get("lock-timeout-ms").map(lock_timeout).transpose()?,
        cancel,
        base_dir: flags.get("base-dir").map(PathBuf::from),
        require_migrations: flags.get("require-dir").is_some(),
        newer: flags.get("newer").map(|v| policy("newer", v)).transpose()?,
        checksum_changed: flags
            .get("checksum-changed")
            .map(|v| policy("checksum-changed", v))
            .transpose()?,
        atomic: flags.get("atomic").is_some(),
        dev: flags.get("dev").is_some(),
        require_order: flags.get("require-order").is_some(),
    })
}

fn migrator(flags: &Flags, cancel: Option<CancelToken>) -> Result<Result<Migrator, Error>, Usage> {
    let opts = options(flags, cancel)?;
    if flags.get("stdin").is_some() {
        // Read and parsed before the database is opened: input that is
        // not a migration list fails without touching it.
        return Ok(
            crate::stdin::read(opts.cancel.as_ref()).and_then(|(list, order)| {
                let (dsn, source) = (flags.required("dsn"), MemorySource(list));
                match order {
                    Some(o) => {
                        let order = o.into_bytes();
                        Migrator::new(dsn, OrderedSource { source, order }, opts)
                    }
                    None => Migrator::new(dsn, source, opts),
                }
            }),
        );
    }
    let dir = DirSource(PathBuf::from(flags.required("dir")));
    Ok(Migrator::new(flags.required("dsn"), dir, opts))
}

/// Runs a parsed command and encodes its result. `Err` only for usage
/// errors found while running (an unreadable `--file`).
fn execute(cmd: &str, flags: &Flags, cancel: Option<CancelToken>) -> Result<Value, Usage> {
    Ok(match cmd {
        "up" => peng_report::up(&match migrator(flags, cancel)? {
            Ok(m) if flags.get("progress").is_some() => m.up_with_progress(&mut write_progress),
            Ok(m) => m.up(),
            Err(e) => UpOutcome {
                error: Some(e),
                ..UpOutcome::default()
            },
        }),
        "down" => peng_report::down(&match migrator(flags, cancel)? {
            Ok(m) => m.down(),
            Err(e) => DownOutcome {
                reverted: None,
                error: Some(e),
            },
        }),
        "adopt" => {
            let how = adopt_how(flags)?;
            peng_report::adopt(&match migrator(flags, cancel)? {
                Ok(m) => m.adopt(how),
                Err(e) => AdoptOutcome {
                    adopted: Vec::new(),
                    error: Some(e),
                },
            })
        }
        "status" => peng_report::status(&migrator(flags, cancel)?.and_then(|m| m.status())),
        "drift" => peng_report::drift(&migrator(flags, cancel)?.and_then(|m| m.drift()).and_then(
            |rep| match rep.error() {
                Some(e) if flags.get("exit-code").is_some() => Err(e),
                _ => Ok(rep),
            },
        )),
        "validate" => {
            let file = flags.required("file");
            // As Go's oracle: an unreadable file is the operation failing
            // (`migrations_dir` with `path`, exit 1), not a usage error.
            let r = std::fs::read(file)
                .map_err(|e| {
                    peng_core::Error::new(
                        peng_core::Category::MigrationsDir,
                        format!("read {file}: {e}"),
                    )
                    .with(|f| f.path = Some(file.to_owned()))
                })
                .and_then(|body| peng_core::validate_migration_sql(flags.required("label"), &body));
            peng_report::validate(&r)
        }
        "normalize-dsn" => {
            let base = flags.get("base-dir").map(PathBuf::from);
            peng_report::normalize_dsn(&peng_core::normalize_dsn(
                flags.required("dsn"),
                base.as_deref(),
            ))
        }
        "version" => peng_report::version(&peng_sqlite::engine_info()),
        other => return Err(Usage(format!("unknown command {other:?}"))),
    })
}

/// `--progress`: one event per line on stderr (contract 1.1), flushed so
/// a reader sees it at once. A failed write (a closed stderr) is ignored:
/// progress never changes the run or its result.
fn write_progress(p: peng_sqlite::Progress<'_>) {
    use std::io::Write;
    if let Some(v) = peng_report::progress(&p) {
        let mut err = std::io::stderr().lock();
        let _ = writeln!(err, "{v}");
        let _ = err.flush();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn args(a: &[&str]) -> Vec<String> {
        a.iter().map(|s| (*s).to_owned()).collect()
    }

    fn spec(name: &str) -> &'static Spec {
        SPECS.iter().find(|s| s.name == name).unwrap()
    }

    #[test]
    fn both_flag_forms_parse_to_the_same_value() {
        let a = parse_flags(spec("up"), &args(&["--dsn", "x=y", "--dir=m=n"])).unwrap();
        assert_eq!(a.get("dsn"), Some("x=y"));
        assert_eq!(a.get("dir"), Some("m=n"));
        let b = parse_flags(spec("up"), &args(&["--dir", "--dsn", "--dsn", "--dir"])).unwrap();
        assert_eq!(b.get("dir"), Some("--dsn"));
        assert_eq!(b.get("dsn"), Some("--dir"));
        let c = parse_flags(spec("normalize-dsn"), &args(&["--dsn="])).unwrap();
        assert_eq!(c.get("dsn"), Some(""));
    }

    #[test]
    fn flag_values_are_checked() {
        let up = spec("up");
        for bad in [
            &["--dsn", "d", "--dir", "m", "--out-of-order", "Warn"][..],
            &["--dsn", "d", "--dir", "m", "--lock-timeout-ms", "-1"],
            &["--dsn", "d", "--dir", "m", "--lock-timeout-ms", ""],
            &["--dsn", "d", "--dir", "m", "--lock-timeout-ms", "1.5"],
            &[
                "--dsn",
                "d",
                "--dir",
                "m",
                "--lock-timeout-ms",
                "99999999999999999999",
            ],
            &["--dsn", "d", "--dir", "m", "--dsn", "e"],
            &["--dsn", "d", "--dir", "m", "-x"],
            &["--dsn", "d", "--dir", "m", "--"],
            &["--dsn", "d", "--dir"],
            &["--dsn", "d"],
            &["--dsn", "d", "--dir", ""],
            &["--dsn", "d", "--dir="],
        ] {
            assert!(parse_flags(up, &args(bad)).is_err(), "{bad:?}");
        }
        assert_eq!(lock_timeout("0"), Ok(Duration::ZERO));
        assert_eq!(lock_timeout("250"), Ok(Duration::from_millis(250)));
        assert_eq!(out_of_order("warn"), Ok(OutOfOrder::Warn));
        assert_eq!(out_of_order("error"), Ok(OutOfOrder::Error));
    }

    #[test]
    fn options_carry_every_flag() {
        let f = parse_flags(
            spec("up"),
            &args(&[
                "--lock-timeout-ms=7",
                "--out-of-order=warn",
                "--base-dir",
                "/b",
                "--dir",
                "m",
                "--dsn",
                "d",
            ]),
        )
        .unwrap();
        let token = CancelToken::new();
        let o = options(&f, Some(token.clone())).unwrap();
        token.cancel();
        assert!(o.cancel.as_ref().is_some_and(CancelToken::is_cancelled));
        assert_eq!(o.out_of_order, OutOfOrder::Warn);
        assert_eq!(o.lock_timeout, Some(Duration::from_millis(7)));
        assert_eq!(o.base_dir, Some(PathBuf::from("/b")));
        let d = options(
            &parse_flags(spec("up"), &args(&["--dsn", "d", "--dir", "m"])).unwrap(),
            None,
        )
        .unwrap();
        assert_eq!(d.out_of_order, OutOfOrder::Error);
        assert_eq!(d.lock_timeout, None);
        assert_eq!(d.base_dir, None);
        assert!(d.cancel.is_none());
    }

    #[test]
    fn empty_dir_and_file_are_missing_but_empty_dsn_and_label_are_values() {
        let missing = |cmd: &str, a: &[&str], flag: &str| {
            let want = if flag == "dir" {
                "missing required flag: one of --dir or --stdin".to_owned()
            } else {
                format!("missing required flag --{flag}")
            };
            assert_eq!(
                parse_flags(spec(cmd), &args(a)).unwrap_err(),
                Usage(want),
                "{cmd} {a:?}"
            );
        };
        for cmd in ["up", "down", "status", "drift"] {
            missing(cmd, &["--dsn", "d", "--dir", ""], "dir");
            missing(cmd, &["--dir=", "--dsn=d"], "dir");
            missing(cmd, &["--dsn=d"], "dir");
            let f = parse_flags(spec(cmd), &args(&["--dsn", "", "--dir", "m"])).unwrap();
            assert_eq!(f.get("dsn"), Some(""));
        }
        missing("validate", &["--label", "l", "--file", ""], "file");
        let v = parse_flags(spec("validate"), &args(&["--label=", "--file", "f"])).unwrap();
        assert_eq!(v.get("label"), Some(""));
        let n = parse_flags(spec("normalize-dsn"), &args(&["--dsn="])).unwrap();
        assert_eq!(n.get("dsn"), Some(""));
    }

    #[test]
    fn stdin_is_a_switch_that_replaces_dir() {
        for cmd in ["up", "down", "status", "drift"] {
            let f = parse_flags(spec(cmd), &args(&["--stdin", "--dsn", "d"])).unwrap();
            assert_eq!(f.get("stdin"), Some(""));
            assert_eq!(f.get("dir"), None);
            let f = parse_flags(spec(cmd), &args(&["--dsn", "d", "--stdin"])).unwrap();
            assert_eq!(f.get("dsn"), Some("d"));
            for bad in [
                &["--dsn", "d", "--stdin", "--dir", "m"][..],
                &["--dsn", "d", "--stdin", "--dir="],
                &["--dsn", "d", "--stdin=x"],
                &["--dsn", "d", "--stdin="],
                &["--dsn", "d", "--stdin", "--stdin"],
                &["--stdin"],
            ] {
                assert!(parse_flags(spec(cmd), &args(bad)).is_err(), "{cmd} {bad:?}");
            }
        }
        // Issue #26: adopt too, with its own required choice.
        let f = parse_flags(
            spec("adopt"),
            &args(&["--stdin", "--dsn", "d", "--through", "1"]),
        )
        .unwrap();
        assert_eq!(f.get("stdin"), Some(""));
        assert_eq!(f.get("dir"), None);
        for (bad, want) in [
            (
                &["--dsn", "d", "--through", "1", "--stdin", "--dir", "m"][..],
                "flags --dir and --stdin are exclusive: give exactly one",
            ),
            (
                &["--dsn", "d", "--through", "1"],
                "missing required flag: one of --dir or --stdin",
            ),
        ] {
            assert_eq!(
                parse_flags(spec("adopt"), &args(bad)).unwrap_err(),
                Usage(want.to_owned())
            );
        }
        for cmd in ["validate", "normalize-dsn", "version"] {
            assert!(
                parse_flags(spec(cmd), &args(&["--stdin"])).is_err(),
                "{cmd}"
            );
        }
    }

    #[test]
    fn switches_take_no_value() {
        for (cmd, bad) in [
            ("up", "--atomic=true"),
            ("up", "--require-dir="),
            ("status", "--require-dir=1"),
            ("drift", "--exit-code=yes"),
            ("down", "--atomic"),
            ("status", "--atomic"),
        ] {
            assert!(
                parse_flags(spec(cmd), &args(&["--dsn", "d", "--dir", "m", bad])).is_err(),
                "{cmd} {bad}"
            );
        }
        for bad in [["--newer", "Error"], ["--checksum-changed", "off"]] {
            let mut a = vec!["--dsn", "d", "--dir", "m"];
            a.extend(bad);
            assert!(parse_flags(spec("up"), &args(&a)).is_err(), "{bad:?}");
        }
        // A switch does not take the next argument as its value.
        let f = parse_flags(
            spec("up"),
            &args(&[
                "--atomic",
                "--dsn",
                "d",
                "--require-dir",
                "--dir",
                "m",
                "--newer=warn",
            ]),
        )
        .unwrap();
        let o = options(&f, None).unwrap();
        assert!(o.atomic && o.require_migrations);
        assert_eq!(o.newer, Some(Policy::Warn));
        assert_eq!(o.checksum_changed, None);
        let d = options(
            &parse_flags(spec("up"), &args(&["--dsn", "d", "--dir", "m"])).unwrap(),
            None,
        )
        .unwrap();
        assert!(!d.atomic && !d.require_migrations && d.newer.is_none());
    }

    #[test]
    fn exit_status_follows_ok() {
        assert_eq!(exit_status(&serde_json::json!({"ok": true})), EXIT_OK);
        let failed = serde_json::json!({"ok": false});
        let want = if peng_core::faults::active(Fault::CliExitZeroOnFailure) {
            EXIT_OK
        } else {
            EXIT_FAILED
        };
        assert_eq!(exit_status(&failed), want);
    }
}
