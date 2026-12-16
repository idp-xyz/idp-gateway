// Package porttest hands out loopback ports to tests that must give a child process or a service an address in its
// command line, so the number has to be known before anything binds it. Test-only: product code must not import it
// (internal/architecture guards the name).
//
// Why not "listen on port 0, close, pass the number on": between the close and the bind the kernel may give the same
// number to another process's outgoing connection or to another test's port-0 listen, and on a busy machine it does
// ("address already in use", about one full run in three). What to use, in order of preference:
//
//  1. Bind once: keep the listener the test opened and hand it (or the service's own report of what it bound, on port 0)
//     on. Nothing here is needed then.
//  2. Address / UDPAddress / Ports: a port the service will bind later. Taken from a range below the kernel's ephemeral
//     range (so outgoing connections and port-0 listens cannot take it) and guarded across processes (go test runs one
//     process per package, in parallel) by an flock per port number held until the test ends. Pair it with Retry
//     when the start can still lose to a program that knows nothing of this package.
//  3. Refused: an address where connecting is refused for certain (a bound socket that never listens, held for the test).
package porttest

import (
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// The range handed out. Fixed ports used by the repo's other suites (the console rig 19300-19330, the stub 19290) are below it.
const (
	Low  = 20000
	High = 27000 // exclusive
)

var (
	// lockDir is shared by every process on the machine (the Python suites use the same one); only this package's own test changes it.
	lockDir = filepath.Join(os.TempDir(), "idp-gateway-porttest")
	mu      sync.Mutex
	held    = map[int]*os.File{}
)

// Reserve takes a port from [lo, hi) that is not in the kernel's ephemeral range, is not locked by another holder
// (this or another process) and is bindable on loopback for both TCP and UDP right now. The returned release gives the
// number back; a process that never calls it (a rig's main) keeps it until it exits, because the lock dies with it.
func Reserve(lo, hi int) (port int, release func(), err error) {
	dir := lockDir
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return 0, nil, err
	}
	elo, ehi := ephemeral()
	for tries := 0; tries < 4000; tries++ {
		p := lo + rand.Intn(hi-lo)
		if p >= elo && p <= ehi {
			continue
		}
		f, err := os.OpenFile(filepath.Join(dir, strconv.Itoa(p)), os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			return 0, nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			continue
		}
		if !bindable(p) {
			f.Close() // closing drops the lock
			continue
		}
		mu.Lock()
		held[p] = f // 释放前一直引用着：文件被回收时描述符会关掉，锁就没了
		mu.Unlock()
		return p, func() {
			mu.Lock()
			delete(held, p)
			mu.Unlock()
			f.Close()
		}, nil
	}
	return 0, nil, fmt.Errorf("porttest: no free port in [%d, %d)", lo, hi)
}

func bindable(p int) bool {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))
	if err != nil {
		return false
	}
	defer l.Close()
	u, err := net.ListenPacket("udp", "127.0.0.1:"+strconv.Itoa(p))
	if err != nil {
		return false
	}
	return u.Close() == nil
}

// ephemeral is the kernel's range for port 0 and outgoing connections; 32768-60999 when it cannot be read.
func ephemeral() (lo, hi int) {
	lo, hi = 32768, 60999
	raw, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return
	}
	f := strings.Fields(string(raw))
	if len(f) == 2 {
		a, e1 := strconv.Atoi(f[0])
		b, e2 := strconv.Atoi(f[1])
		if e1 == nil && e2 == nil {
			lo, hi = a, b
		}
	}
	return
}

// Ports reserves n distinct ports for the test, released when it ends.
func Ports(t testing.TB, n int) []int {
	t.Helper()
	out := make([]int, 0, n)
	for len(out) < n {
		p, release, err := Reserve(Low, High)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		out = append(out, p)
	}
	return out
}

// Address is "127.0.0.1:port" for a port the test's service will bind later (TCP or UDP: the number is free in both).
func Address(t testing.TB) string {
	t.Helper()
	return "127.0.0.1:" + strconv.Itoa(Ports(t, 1)[0])
}

// UDPAddress is the same, named for the UDP call sites.
func UDPAddress(t testing.TB) string {
	t.Helper()
	return Address(t)
}

// Refused is a loopback TCP address where nobody listens and a connection is refused for certain: the socket is bound
// (so no other program can take the number) and never listens, and is held until the test ends. A closed listener's
// address would not do: the number can be taken before the test connects.
func Refused(t testing.TB) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("127.0.0.1:%d", name.(*syscall.SockaddrInet4).Port)
}

// InUse reports whether text (an error, a child's output) says a bind lost: "address already in use".
func InUse(text string) bool {
	return strings.Contains(strings.ToLower(text), "address already in use")
}

// Retry runs start up to attempts times. start gets the attempt number and returns an error when the service could
// not start; a failure whose text says the address was in use is retried (start picks a fresh port itself), any other
// failure is returned at once. The last error is returned if every attempt lost.
func Retry(t testing.TB, attempts int, start func(attempt int) error) {
	t.Helper()
	var err error
	for i := 1; i <= attempts; i++ {
		if err = start(i); err == nil {
			return
		}
		if !InUse(err.Error()) {
			break
		}
		t.Logf("porttest: attempt %d lost the port, trying again: %v", i, err)
	}
	t.Fatal(err)
}
