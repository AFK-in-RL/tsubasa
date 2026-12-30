// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"strings"
	"testing"
)

func TestParseSystemPortsAllows65535(t *testing.T) {
	first, last := parseSystemPorts("10240\t65535\n")
	if first != 10240 || last != 65535 {
		t.Fatalf("parseSystemPorts(10240 65535) = (%d, %d), want (10240, 65535)", first, last)
	}
	first, last = parseSystemPorts("10000 65535")
	if first != 10000 || last != 65535 {
		t.Fatalf("parseSystemPorts(10000 65535) = (%d, %d), want (10000, 65535)", first, last)
	}
	first, last = parseSystemPorts("invalid")
	if first != 32768 || last != 60999 {
		t.Fatalf("parseSystemPorts(invalid) = (%d, %d), want (32768, 60999)", first, last)
	}
}

func TestLentPortsWith65535(t *testing.T) {
	own := []uint16{15300, 15301, 15302, 15303, 15304, 15305, 15306, 15307}
	from, to := lentPorts(10240, 65535, own)
	if from != 15308 || to != 65535 {
		t.Fatalf("lentPorts(10240, 65535, 15300..15307) = (%d, %d), want (15308, 65535)", from, to)
	}
	from, to = lentPorts(10000, 65535, nil)
	if from != 10000 || to != 65535 {
		t.Fatalf("lentPorts(10000, 65535, nil) = (%d, %d), want (10000, 65535)", from, to)
	}
}

func TestLendRulesDynamicTimeoutAndStaticOwn(t *testing.T) {
	rules := lendRules("tsubasa_lent_test", []backNet{{fam: "ip", out: "eth0", subnet: "10.0.0.0/24"}}, []uint16{15300}, 15308, 65535)
	if !strings.Contains(rules, "flags dynamic,timeout;") || !strings.Contains(rules, "timeout ") {
		t.Fatalf("expected dynamic hosts set to have timeout, got:\n%s", rules)
	}
	if !strings.Contains(rules, "update @hosts { meta l4proto . th dport }") {
		t.Fatalf("expected asked chain to refresh @hosts with update, got:\n%s", rules)
	}
	if !strings.Contains(rules, "set own {") || !strings.Contains(rules, "udp . 15300, tcp . 15300") {
		t.Fatalf("expected static own set with pre-seeded own ports, got:\n%s", rules)
	}
}
