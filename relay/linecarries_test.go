// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/cc"
	"github.com/AFK-in-RL/tsubasa/link"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

func measuredLink(t *testing.T, seed byte, r cc.Resume) (*link.Link, []byte, cc.Resume) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	psk := make([]byte, crypto.PSKSize)
	psk[0] = seed
	caps := crypto.CapStream | crypto.Cap312 | crypto.CapLine | crypto.CapThirds
	init, err := crypto.NewInitiator(psk)
	must(err)
	init.Announce(caps)
	resp := crypto.NewResponder(psk)
	resp.Announce(caps)
	hello, err := init.Hello()
	must(err)
	ans, srvSess, err := resp.Accept(hello)
	must(err)
	cliSess, err := init.Finish(ans)
	must(err)
	cli, err := link.New(cliSess, sizing.Window{}, 1200, sizing.PadUp)
	must(err)
	srv, err := link.New(srvSess, sizing.Window{}, 1200, sizing.PadUp)
	must(err)
	cli.WantReports(link.ReportEvery)
	srv.WantReports(link.ReportEvery)

	big := make([]byte, crypto.ThirdMost+64)
	ws, err := cli.Encode(big)
	must(err)
	for _, w := range ws {
		_, err = srv.Decode(w)
		must(err)
	}
	srv.ReportNow(0, false)
	if !srv.SayLine(r) {
		t.Fatal("SayLine returned false")
	}
	sws, err := srv.Encode(big)
	must(err)
	for _, w := range append(sws, srv.TellNow()) {
		if len(w) > 0 {
			_, err = cli.Decode(w)
			must(err)
		}
	}
	if !cli.BothWays() || cli.Line() == nil {
		t.Fatalf("setup incomplete: BothWays=%v Line=%v", cli.BothWays(), cli.Line())
	}
	return cli, psk, *cli.Line()
}

func TestStaleLinkDoesNotPolluteSitesCache(t *testing.T) {
	cliA, psk, wantA := measuredLink(t, 11, cc.Resume{Bandwidth: 2_500_000, All: 3_000_000, MinRTT: 40 * time.Millisecond})
	cliB, _, wantB := measuredLink(t, 51, cc.Resume{Bandwidth: 8_000_000, All: 9_000_000, MinRTT: 90 * time.Millisecond})
	addrA, addrB := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("203.0.113.1")
	fromA, fromB := net.IPv4(198, 51, 100, 1), net.IPv4(127, 0, 0, 1)

	sites := new(Sites)
	c := newClient(nil, nil, Config{PSK: psk, Sites: sites}, 0)
	c.link, c.sessionOf, c.wayOut, c.underTCP = cliA, "192.0.2.1:443", fromA, false
	c.lineCarries(cliA)
	if got := sites.line(addrA, fromA, false); got == nil || *got != wantA {
		t.Fatalf("current lineCarries = %v, want %+v", got, wantA)
	}
	if !c.thirdsPass(cliA) || !sites.thirds(addrA, fromA) {
		t.Fatal("current thirdsPass did not record active link")
	}

	// After switching to B (and swapping Sites), stale callbacks for A must not pollute B.
	sitesB := new(Sites)
	c.set.Store(&settings{Config: Config{PSK: psk, Sites: sitesB}})
	c.link, c.sessionOf, c.wayOut, c.underTCP = cliB, "203.0.113.1:443", fromB, false
	c.lineCarries(cliA)
	c.thirdsPass(cliA)
	if got := sitesB.line(addrB, fromB, false); got != nil {
		t.Errorf("stale link A polluted B line cache: %+v", *got)
	}
	if sitesB.thirds(addrB, fromB) {
		t.Errorf("stale link A polluted B thirds cache")
	}

	// Concurrent session swaps must never cross-pollinate A and B keys or Sites.
	sitesA, sitesB := new(Sites), new(Sites)
	setA, setB := &settings{Config: Config{PSK: psk, Sites: sitesA}}, &settings{Config: Config{PSK: psk, Sites: sitesB}}
	c.set.Store(setA)
	c.link, c.sessionOf, c.wayOut, c.underTCP = cliA, "192.0.2.1:443", fromA, false
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := range 1000 {
			c.mu.Lock()
			if i%2 == 0 {
				c.set.Store(setB)
				c.link, c.sessionOf, c.wayOut, c.underTCP = cliB, "203.0.113.1:443", fromB, false
			} else {
				c.set.Store(setA)
				c.link, c.sessionOf, c.wayOut, c.underTCP = cliA, "192.0.2.1:443", fromA, false
			}
			c.mu.Unlock()
		}
	}()
	run := func(l *link.Link) {
		defer wg.Done()
		for range 1000 {
			c.lineCarries(l)
			c.thirdsPass(l)
		}
	}
	go run(cliA)
	go run(cliB)
	wg.Wait()
	if sitesA.line(addrB, fromB, false) != nil || sitesA.thirds(addrB, fromB) ||
		sitesB.line(addrA, fromA, false) != nil || sitesB.thirds(addrA, fromA) {
		t.Error("concurrent switch cross-pollinated Sites caches")
	}
	if got := sitesA.line(addrA, fromA, false); got != nil && *got != wantA {
		t.Errorf("sitesA[A] = %+v, want %+v", *got, wantA)
	}
	if got := sitesB.line(addrB, fromB, false); got != nil && *got != wantB {
		t.Errorf("sitesB[B] = %+v, want %+v", *got, wantB)
	}
}
