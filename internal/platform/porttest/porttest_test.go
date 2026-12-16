package porttest

import (
	"math/rand"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestAddressesAreDistinctOutsideTheEphemeralRangeAndFree(t *testing.T) {
	elo, ehi := ephemeral()
	seen := map[int]bool{}
	for i := 0; i < 50; i++ {
		_, port, _ := net.SplitHostPort(Address(t))
		p, _ := strconv.Atoi(port)
		if seen[p] || p < Low || p >= High || (p >= elo && p <= ehi) {
			t.Fatalf("port %d: repeated or outside [%d,%d) or ephemeral %d-%d", p, Low, High, elo, ehi)
		}
		seen[p] = true
		if !bindable(p) {
			t.Fatalf("port %d is not free", p)
		}
	}
}

func TestAReservedPortIsNotHandedOutAgainUntilReleased(t *testing.T) {
	// A lock directory of its own: two copies of this test running at once must not fight over the same port.
	old := lockDir
	lockDir = t.TempDir()
	t.Cleanup(func() { lockDir = old })
	base := Low + rand.Intn(High-Low-1)
	p, release, err := Reserve(base, base+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Reserve(base, base+1); err == nil {
		t.Fatal("the same port was handed out twice")
	}
	release()
	p2, release2, err := Reserve(base, base+1)
	if err != nil || p2 != p {
		t.Fatalf("after release: %d %v", p2, err)
	}
	release2()
}

func TestRefusedRefusesAndKeepsItsNumber(t *testing.T) {
	addr := Refused(t)
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Fatal("connected to an address that must refuse")
	}
	if l, err := net.Listen("tcp", addr); err == nil {
		l.Close()
		t.Fatal("the number is not held")
	}
}

func TestInUse(t *testing.T) {
	if !InUse("listen tcp 127.0.0.1:1: bind: address already in use") || InUse("permission denied") {
		t.Fatal("InUse")
	}
}
