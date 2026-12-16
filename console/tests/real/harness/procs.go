package main

import (
	"bufio"
	"bytes"
	"fmt"
	"go.idp.xyz/idp-gateway/internal/platform/porttest"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 子进程：由一个固定在一个系统线程上的协程来启动，这样 Pdeathsig 才可靠（它跟着创建进程的那个线程走）。
// 本程序被杀时子进程跟着被杀；正常结束时 stopAll 先 SIGTERM 再 SIGKILL。

type spawnReq struct {
	cmd  *exec.Cmd
	done chan error
}

var spawner = make(chan spawnReq)

func init() {
	go func() {
		runtime.LockOSThread()
		for r := range spawner {
			r.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
			r.done <- r.cmd.Start()
		}
	}()
}

type proc struct {
	name string
	cmd  *exec.Cmd
	mu   sync.Mutex
	tail bytes.Buffer
	exit chan struct{}
}

func (p *proc) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tail.String()
}

// startProc 启动一个进程。它的 stdout 与 stderr 的每一行写进 logFile，同时交给 onLine（可为 nil）；最后 8 KiB 留在内存里给排错用。
func startProc(name, logFile string, onLine func(string), bin string, args ...string) (*proc, error) {
	cmd := exec.Command(bin, args...)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	p := &proc{name: name, cmd: cmd, exit: make(chan struct{})}
	out, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	spawner <- spawnReq{cmd: cmd, done: done}
	if err := <-done; err != nil {
		_ = out.Close()
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			fmt.Fprintln(out, line)
			p.mu.Lock()
			p.tail.WriteString(line + "\n")
			if p.tail.Len() > 8192 {
				rest := append([]byte(nil), p.tail.Bytes()[p.tail.Len()-8192:]...)
				p.tail.Reset()
				p.tail.Write(rest)
			}
			p.mu.Unlock()
			if onLine != nil {
				onLine(line)
			}
		}
		_ = out.Close()
	}()
	go func() {
		_ = cmd.Wait()
		_ = pw.Close()
		close(p.exit)
	}()
	return p, nil
}

func (p *proc) stop() {
	if p == nil || p.cmd.Process == nil {
		return
	}
	select {
	case <-p.exit:
		return
	default:
	}
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-p.exit:
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.exit
	}
}

// waitPort 等一个 TCP 端口连得上，进程提前退出就报错并带上它的输出。
func waitPort(p *proc, addr string) error {
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		select {
		case <-p.exit:
			return fmt.Errorf("%s exited early:\n%s", p.name, p.output())
		default:
		}
		if c, err := net.Dial("tcp", addr); err == nil {
			_ = c.Close()
			return nil
		}
	}
	return fmt.Errorf("%s: %s not ready:\n%s", p.name, addr, p.output())
}

func waitLine(p *proc, substr string) error {
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		select {
		case <-p.exit:
			return fmt.Errorf("%s exited early:\n%s", p.name, p.output())
		default:
		}
		if strings.Contains(p.output(), substr) {
			return nil
		}
	}
	return fmt.Errorf("%s: never said %q:\n%s", p.name, substr, p.output())
}

func goBuild(repo, outDir, pkg string) (string, error) {
	bin := filepath.Join(outDir, filepath.Base(pkg))
	cmd := exec.Command("go", "build", "-o", bin, pkg)
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %w\n%s", pkg, err, out)
	}
	return bin, nil
}

// portPool 在 19300 到 19330 里挑端口（在内核临时范围之外，别的进程的出站连接拿不到）。挑的时候取 porttest 的跨进程锁并一直握着，
// 直到架子退出：两个架子同时跑也不会挑到同一个号；号本身 TCP 和 UDP 都空着。taken 是这个架子已经分出去的。
type portPool struct {
	next  int
	hi    int
	taken map[int]bool
}

func (pp *portPool) pick() (int, error) {
	for ; pp.next <= pp.hi; pp.next++ {
		if pp.taken[pp.next] {
			continue
		}
		if _, _, err := porttest.Reserve(pp.next, pp.next+1); err != nil {
			continue // 锁在别人手里，或者有人在用；锁不放，架子退出时随进程一起没
		}
		pp.taken[pp.next] = true
		return pp.next, nil
	}
	return 0, fmt.Errorf("no free port left between 19300 and 19330")
}

func (pp *portPool) tcp() (int, error) { return pp.pick() }

func (pp *portPool) udp() (int, error) { return pp.pick() }
