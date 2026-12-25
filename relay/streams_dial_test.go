// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"context"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
)

func TestConfigValidateStreamIP(t *testing.T) {
	base := Config{PSK: make([]byte, crypto.PSKSize), MaxWire: 1452}
	for _, valid := range []string{"", "auto", "ipv4-first", "ipv4", "ipv6"} {
		cfg := base
		cfg.StreamIP = valid
		if err := cfg.Validate(); err != nil {
			t.Errorf("StreamIP=%q rejected: %v", valid, err)
		}
	}
	for _, invalid := range []string{"v4", "4", "ipv4_first", "prefer-v4"} {
		cfg := base
		cfg.StreamIP = invalid
		if err := cfg.Validate(); err == nil {
			t.Errorf("StreamIP=%q accepted, want error", invalid)
		}
	}
}

func TestDialWithIPPolicy(t *testing.T) {
	dual := []net.IPAddr{
		{IP: net.ParseIP("2001:db8::1")},
		{IP: net.ParseIP("203.0.113.10")},
	}
	v6Only := []net.IPAddr{
		{IP: net.ParseIP("2001:db8::2")},
	}
	v4Only := []net.IPAddr{
		{IP: net.ParseIP("203.0.113.20")},
	}
	fakeConn := func() net.Conn {
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1
	}

	t.Run("auto delegates directly", func(t *testing.T) {
		var calls []string
		c, err := dialWithIPPolicy(context.Background(), "auto", "tcp", "example.com:443",
			func(context.Context, string) ([]net.IPAddr, error) {
				t.Fatal("lookup must not be called for auto")
				return nil, nil
			},
			func(_ context.Context, netw, addr string) (net.Conn, error) {
				calls = append(calls, netw+" "+addr)
				return fakeConn(), nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		_ = c.Close()
		if want := []string{"tcp example.com:443"}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("ipv4-first prefers IPv4 over IPv6 on dual-stack host", func(t *testing.T) {
		var calls []string
		c, err := dialWithIPPolicy(context.Background(), "ipv4-first", "tcp", "example.com:443",
			func(context.Context, string) ([]net.IPAddr, error) { return dual, nil },
			func(_ context.Context, netw, addr string) (net.Conn, error) {
				calls = append(calls, netw+" "+addr)
				return fakeConn(), nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		_ = c.Close()
		if want := []string{"tcp4 203.0.113.10:443"}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("ipv4-first falls back to IPv6 for IPv6-only host", func(t *testing.T) {
		var calls []string
		c, err := dialWithIPPolicy(context.Background(), "ipv4-first", "tcp", "v6.example.com:443",
			func(context.Context, string) ([]net.IPAddr, error) { return v6Only, nil },
			func(_ context.Context, netw, addr string) (net.Conn, error) {
				calls = append(calls, netw+" "+addr)
				return fakeConn(), nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		_ = c.Close()
		if want := []string{"tcp6 [2001:db8::2]:443"}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("ipv4-first falls back to IPv6 when IPv4 dial fails", func(t *testing.T) {
		var calls []string
		c, err := dialWithIPPolicy(context.Background(), "ipv4-first", "tcp", "example.com:443",
			func(context.Context, string) ([]net.IPAddr, error) { return dual, nil },
			func(_ context.Context, netw, addr string) (net.Conn, error) {
				calls = append(calls, netw+" "+addr)
				if netw == "tcp4" {
					return nil, errors.New("ipv4 unreachable")
				}
				return fakeConn(), nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		_ = c.Close()
		want := []string{"tcp4 203.0.113.10:443", "tcp6 [2001:db8::1]:443"}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("ipv4-first allows literal IPv6 directly", func(t *testing.T) {
		var calls []string
		c, err := dialWithIPPolicy(context.Background(), "ipv4-first", "tcp", "[2001:db8::9]:443",
			func(context.Context, string) ([]net.IPAddr, error) {
				t.Fatal("lookup must not be called for literal IP")
				return nil, nil
			},
			func(_ context.Context, netw, addr string) (net.Conn, error) {
				calls = append(calls, netw+" "+addr)
				return fakeConn(), nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		_ = c.Close()
		if want := []string{"tcp [2001:db8::9]:443"}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("ipv4-first respects parent context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var calls []string
		_, err := dialWithIPPolicy(ctx, "ipv4-first", "tcp", "example.com:443",
			func(context.Context, string) ([]net.IPAddr, error) { return dual, nil },
			func(_ context.Context, netw, addr string) (net.Conn, error) {
				calls = append(calls, netw+" "+addr)
				cancel()
				return nil, context.Canceled
			})
		if err == nil {
			t.Fatal("expected error when parent context is cancelled")
		}
		if want := []string{"tcp4 203.0.113.10:443"}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("ipv4-first handles dual-stack IPv4 timeout fallback", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		var calls []string
		c, err := dialWithIPPolicy(ctx, "ipv4-first", "tcp", "example.com:443",
			func(context.Context, string) ([]net.IPAddr, error) { return dual, nil },
			func(dctx context.Context, netw, addr string) (net.Conn, error) {
				calls = append(calls, netw+" "+addr)
				if netw == "tcp4" {
					<-dctx.Done()
					return nil, dctx.Err()
				}
				return fakeConn(), nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		_ = c.Close()
		want := []string{"tcp4 203.0.113.10:443", "tcp6 [2001:db8::1]:443"}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("ipv4 and ipv6 enforce family strictly", func(t *testing.T) {
		_, err := dialWithIPPolicy(context.Background(), "ipv4", "tcp", "[2001:db8::1]:443",
			nil, func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("dial must not be called for literal IPv6 under ipv4")
				return nil, nil
			})
		if err == nil || !strings.Contains(err.Error(), "ipv4") {
			t.Fatalf("expected ipv4 refusal, got %v", err)
		}

		_, err = dialWithIPPolicy(context.Background(), "ipv6", "tcp", "203.0.113.1:443",
			nil, func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("dial must not be called for literal IPv4 under ipv6")
				return nil, nil
			})
		if err == nil || !strings.Contains(err.Error(), "ipv6") {
			t.Fatalf("expected ipv6 refusal, got %v", err)
		}

		var v4Calls, v6Calls []string
		c, err := dialWithIPPolicy(context.Background(), "ipv4", "udp", "v4.example.com:53",
			func(context.Context, string) ([]net.IPAddr, error) { return v4Only, nil },
			func(_ context.Context, netw, addr string) (net.Conn, error) {
				v4Calls = append(v4Calls, netw+" "+addr)
				return fakeConn(), nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		_ = c.Close()
		if want := []string{"udp4 v4.example.com:53"}; !reflect.DeepEqual(v4Calls, want) {
			t.Fatalf("v4Calls = %v, want %v", v4Calls, want)
		}

		c, err = dialWithIPPolicy(context.Background(), "ipv6", "udp", "v6.example.com:53",
			func(context.Context, string) ([]net.IPAddr, error) { return v6Only, nil },
			func(_ context.Context, netw, addr string) (net.Conn, error) {
				v6Calls = append(v6Calls, netw+" "+addr)
				return fakeConn(), nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		_ = c.Close()
		if want := []string{"udp6 v6.example.com:53"}; !reflect.DeepEqual(v6Calls, want) {
			t.Fatalf("v6Calls = %v, want %v", v6Calls, want)
		}
	})
}

func TestServerDialTargetRefusesLoopbackWithStreamIP(t *testing.T) {
	for _, policy := range []string{"ipv4-first", "ipv4"} {
		t.Run(policy, func(t *testing.T) {
			s := &Server{cfg: Config{StreamIP: policy}}
			dial := s.dialTarget("tcp")
			_, err := dial(context.Background(), "127.0.0.1:1")
			if err == nil || !strings.Contains(err.Error(), "refusing a stream to 127.0.0.1") {
				t.Fatalf("policy=%s: expected loopback refusal, got %v", policy, err)
			}
		})
	}
}
