// A standard-library-only musl application. No Capybara-specific bindings.
use std::cell::Cell;
use std::io::{ErrorKind, Read, Write};
use std::net::{TcpListener, TcpStream, UdpSocket};
use std::sync::{Arc, Barrier};
use std::{env, fs, process, thread, time::Duration};

thread_local! { static LOCAL: Cell<u32> = const { Cell::new(37) }; }

fn threads() {
    let gate = Arc::new(Barrier::new(5));
    let mut workers = vec![];
    for i in 0..4 {
        let gate = gate.clone();
        workers.push(thread::spawn(move || {
            assert_eq!(LOCAL.get(), 37);
            LOCAL.set(i);
            gate.wait();
            thread::sleep(Duration::from_millis(5));
            assert_eq!(LOCAL.get(), i);
            i
        }));
    }
    gate.wait();
    assert_eq!(
        workers.into_iter().map(|w| w.join().unwrap()).sum::<u32>(),
        6
    );
    assert_eq!(LOCAL.get(), 37);
}

fn network() {
    let server = TcpListener::bind(("127.0.0.1", 0)).unwrap();
    let addr = server.local_addr().unwrap();
    let client = thread::spawn(move || {
        thread::sleep(Duration::from_millis(5));
        let mut conn = TcpStream::connect(addr).unwrap();
        conn.write_all(&vec![65; 128 * 1024]).unwrap();
        let mut response = String::new();
        conn.read_to_string(&mut response).unwrap();
        assert_eq!(response, "done");
    });
    let (mut stream, _) = server.accept().unwrap();
    let mut buf = vec![0; 128 * 1024];
    stream.read_exact(&mut buf).unwrap();
    assert!(buf.iter().all(|byte| *byte == 65));
    stream.write_all(b"done").unwrap();
    drop(stream);
    client.join().unwrap();
    let udp = UdpSocket::bind(("127.0.0.1", 0)).unwrap();
    let timeout = Some(Duration::from_millis(20));
    udp.set_read_timeout(timeout).unwrap();
    assert_eq!(udp.read_timeout().unwrap(), timeout);
    assert_eq!(
        udp.recv_from(&mut buf).unwrap_err().kind(),
        ErrorKind::WouldBlock
    );
    udp.set_nonblocking(true).unwrap();
    udp.send_to(b"packet", udp.local_addr().unwrap()).unwrap();
    let (n, _) = udp.recv_from(&mut buf).unwrap();
    assert_eq!(&buf[..n], b"packet");
}

fn main() {
    if env::args().nth(1).as_deref() == Some("child") {
        println!("child {}", env::var("WORD").unwrap());
        process::exit(23);
    }
    println!("rust pid {}", process::id());
    assert_eq!(env::current_exe().unwrap().to_str(), Some("/bin/rust"));
    fs::write("/tmp/test", b"capybara").unwrap();
    assert_eq!(fs::read_to_string("/tmp/test").unwrap(), "capybara");
    println!("rust files ok");
    threads();
    println!("rust threads ok");
    network();
    println!("rust network ok");
    let child = process::Command::new(env::current_exe().unwrap())
        .arg("child")
        .env("WORD", "process")
        .output()
        .unwrap();
    assert_eq!(child.status.code(), Some(23));
    assert_eq!(child.stdout, b"child process\n");
    println!("rust ok");
}
