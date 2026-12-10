//! lock-probe <sidecar> try|hold-ms N
//! try: prints "locked" if the exclusive lock was taken, "busy" if another
//! process holds it. hold-ms N: takes the lock, prints "held", sleeps N ms.
use std::fs::OpenOptions;
use std::io::Write;
fn main() {
    let a: Vec<String> = std::env::args().collect();
    let f = OpenOptions::new().create(true).read(true).write(true).open(&a[1]).expect("open");
    match a[2].as_str() {
        "try" => match f.try_lock() {
            Ok(()) => println!("locked"),
            Err(std::fs::TryLockError::WouldBlock) => println!("busy"),
            Err(e) => panic!("{e:?}"),
        },
        "hold-ms" => {
            f.lock().expect("lock");
            println!("held");
            std::io::stdout().flush().unwrap();
            std::thread::sleep(std::time::Duration::from_millis(a[3].parse().unwrap()));
        }
        _ => panic!("usage"),
    }
}
