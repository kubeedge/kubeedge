//go:build linux

/*
Copyright 2026 The KubeEdge Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package util

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	utiliptables "k8s.io/kubernetes/pkg/util/iptables"
)

type fakeIPTables struct {
	protocol utiliptables.Protocol
	present  bool
	saveErr  error
	tables   map[utiliptables.Table]*fakeTable
}

type fakeTable struct {
	chains map[utiliptables.Chain][][]string
}

func newFakeIPTables() *fakeIPTables {
	return &fakeIPTables{
		protocol: utiliptables.ProtocolIPv4,
		present:  true,
		tables:   make(map[utiliptables.Table]*fakeTable),
	}
}

func (f *fakeIPTables) table(table utiliptables.Table) *fakeTable {
	t, ok := f.tables[table]
	if !ok {
		t = &fakeTable{chains: make(map[utiliptables.Chain][][]string)}
		f.tables[table] = t
	}
	return t
}

func (f *fakeIPTables) addChain(table utiliptables.Table, chain utiliptables.Chain) {
	t := f.table(table)
	if _, ok := t.chains[chain]; !ok {
		t.chains[chain] = nil
	}
}

func (f *fakeIPTables) addRule(table utiliptables.Table, chain utiliptables.Chain, args ...string) {
	f.addChain(table, chain)
	copied := append([]string(nil), args...)
	f.table(table).chains[chain] = append(f.table(table).chains[chain], copied)
}

func (f *fakeIPTables) hasChain(table utiliptables.Table, chain utiliptables.Chain) bool {
	t, ok := f.tables[table]
	if !ok {
		return false
	}
	_, ok = t.chains[chain]
	return ok
}

func (f *fakeIPTables) rules(table utiliptables.Table, chain utiliptables.Chain) [][]string {
	t, ok := f.tables[table]
	if !ok {
		return nil
	}
	return t.chains[chain]
}

func (f *fakeIPTables) EnsureChain(table utiliptables.Table, chain utiliptables.Chain) (bool, error) {
	existed := f.hasChain(table, chain)
	f.addChain(table, chain)
	return existed, nil
}

func (f *fakeIPTables) FlushChain(table utiliptables.Table, chain utiliptables.Chain) error {
	if !f.hasChain(table, chain) {
		return fmt.Errorf("No chain/target/match by that name")
	}
	f.table(table).chains[chain] = nil
	return nil
}

func (f *fakeIPTables) DeleteChain(table utiliptables.Table, chain utiliptables.Chain) error {
	if !f.hasChain(table, chain) {
		return fmt.Errorf("No chain/target/match by that name")
	}
	if len(f.table(table).chains[chain]) > 0 {
		return fmt.Errorf("Chain is not empty")
	}
	for _, rules := range f.table(table).chains {
		for _, rule := range rules {
			for i := 0; i < len(rule)-1; i++ {
				switch rule[i] {
				case "-j", "--jump", "-g", "--goto":
					if utiliptables.Chain(rule[i+1]) == chain {
						return fmt.Errorf("CHAIN_DEL failed (Device or resource busy): chain %s", chain)
					}
				}
			}
		}
	}
	delete(f.table(table).chains, chain)
	return nil
}

func (f *fakeIPTables) ChainExists(table utiliptables.Table, chain utiliptables.Chain) (bool, error) {
	return f.hasChain(table, chain), nil
}

func (f *fakeIPTables) EnsureRule(position utiliptables.RulePosition, table utiliptables.Table, chain utiliptables.Chain, args ...string) (bool, error) {
	f.addRule(table, chain, args...)
	return false, nil
}

func (f *fakeIPTables) DeleteRule(table utiliptables.Table, chain utiliptables.Chain, args ...string) error {
	if !f.hasChain(table, chain) {
		return fmt.Errorf("No chain/target/match by that name")
	}
	rules := f.table(table).chains[chain]
	want := strings.Join(args, " ")
	for i, rule := range rules {
		if strings.Join(rule, " ") == want {
			f.table(table).chains[chain] = append(rules[:i], rules[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("No chain/target/match by that name")
}

func (f *fakeIPTables) IsIPv6() bool { return f.protocol == utiliptables.ProtocolIPv6 }

func (f *fakeIPTables) Protocol() utiliptables.Protocol { return f.protocol }

func (f *fakeIPTables) SaveInto(table utiliptables.Table, buffer *bytes.Buffer) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	buffer.Reset()
	fmt.Fprintf(buffer, "*%s\n", table)
	t, ok := f.tables[table]
	if ok {
		for chain, rules := range t.chains {
			fmt.Fprintf(buffer, ":%s - [0:0]\n", chain)
			for _, rule := range rules {
				fmt.Fprintf(buffer, "-A %s %s\n", chain, quoteArgs(rule))
			}
		}
	}
	buffer.WriteString("COMMIT\n")
	return nil
}

func quoteArgs(args []string) string {
	quoted := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if (args[i] == "--comment" || args[i] == "-m") && i+1 < len(args) && args[i] == "--comment" {
			quoted = append(quoted, args[i], fmt.Sprintf("%q", args[i+1]))
			i++
			continue
		}
		quoted = append(quoted, args[i])
	}
	return strings.Join(quoted, " ")
}

func (f *fakeIPTables) Restore(table utiliptables.Table, data []byte, flush utiliptables.FlushFlag, counters utiliptables.RestoreCountersFlag) error {
	return nil
}

func (f *fakeIPTables) RestoreAll(data []byte, flush utiliptables.FlushFlag, counters utiliptables.RestoreCountersFlag) error {
	return nil
}

func (f *fakeIPTables) Monitor(canary utiliptables.Chain, tables []utiliptables.Table, reloadFunc func(), interval time.Duration, stopCh <-chan struct{}) {
}

func (f *fakeIPTables) HasRandomFully() bool { return false }

func (f *fakeIPTables) Present() bool { return f.present }

func seedEdgeNodeRules(f *fakeIPTables) {
	// Keep a normal host rule so we can check it is still there after cleanup.
	f.addChain(utiliptables.TableNAT, utiliptables.ChainPrerouting)
	f.addChain(utiliptables.TableNAT, utiliptables.ChainOutput)
	f.addChain(utiliptables.TableNAT, utiliptables.ChainPostrouting)
	f.addRule(utiliptables.TableNAT, utiliptables.ChainPostrouting, "-s", "10.0.0.0/8", "-j", "MASQUERADE")

	// EdgeMesh userspace proxy rules from issue 6566.
	f.addChain(utiliptables.TableNAT, "KUBE-PORTALS-CONTAINER")
	f.addChain(utiliptables.TableNAT, "KUBE-PORTALS-HOST")
	f.addRule(utiliptables.TableNAT, utiliptables.ChainPrerouting,
		"-m", "comment", "--comment", "handle ClusterIPs; NOTE: this must be before the NodePort rules",
		"-j", "KUBE-PORTALS-CONTAINER")
	f.addRule(utiliptables.TableNAT, utiliptables.ChainOutput,
		"-m", "comment", "--comment", "handle ClusterIPs; NOTE: this must be before the NodePort rules",
		"-j", "KUBE-PORTALS-HOST")
	f.addRule(utiliptables.TableNAT, "KUBE-PORTALS-HOST",
		"-p", "tcp", "-m", "comment", "--comment", "kubeedge/cloudcore:cloudhub-https",
		"-m", "tcp", "--dport", "10002", "-j", "DNAT", "--to-destination", "169.254.96.16:42897")

	// Cloud iptables manager rules.
	f.addChain(utiliptables.TableNAT, "TUNNEL-PORT")
	f.addRule(utiliptables.TableNAT, utiliptables.ChainOutput,
		"-m", "comment", "--comment", "kubeedge tunnel port", "-j", "TUNNEL-PORT")
	f.addRule(utiliptables.TableNAT, "TUNNEL-PORT",
		"-p", "tcp", "-j", "DNAT", "--dport", "10003", "--to", "10.0.0.8:10350")

	// Edged kubelet rules.
	f.addChain(utiliptables.TableFilter, utiliptables.ChainInput)
	f.addChain(utiliptables.TableFilter, utiliptables.ChainOutput)
	f.addChain(utiliptables.TableFilter, "KUBE-FIREWALL")
	f.addRule(utiliptables.TableFilter, utiliptables.ChainInput, "-j", "KUBE-FIREWALL")
	f.addRule(utiliptables.TableFilter, "KUBE-FIREWALL",
		"-m", "comment", "--comment", "block incoming localnet connections", "-j", "DROP")
	f.addChain(utiliptables.TableMangle, "KUBE-IPTABLES-HINT")
}

var kubeProxyChains = []utiliptables.Chain{"KUBE-SERVICES", "KUBE-SVC-A", "KUBE-SEP-A", "KUBE-MARK-MASQ"}

// seedKubeProxyRules adds service chains that jump from one to the next.
func seedKubeProxyRules(f *fakeIPTables) {
	f.addRule(utiliptables.TableNAT, utiliptables.ChainPrerouting, "-j", string(kubeProxyChains[0]))
	for i := 0; i < len(kubeProxyChains)-1; i++ {
		f.addRule(utiliptables.TableNAT, kubeProxyChains[i], "-j", string(kubeProxyChains[i+1]))
	}
	f.addRule(utiliptables.TableNAT, kubeProxyChains[len(kubeProxyChains)-1], "-j", "MARK", "--set-xmark", "0x4000/0x4000")
}

func withFakeIPTables(t *testing.T, clients ...utiliptables.Interface) {
	t.Helper()
	orig := newIPTablesClients
	newIPTablesClients = func() []utiliptables.Interface { return clients }
	t.Cleanup(func() { newIPTablesClients = orig })
}

func TestCleanIPTablesRemovesKubeEdgeRules(t *testing.T) {
	fake := newFakeIPTables()
	seedEdgeNodeRules(fake)
	withFakeIPTables(t, fake)

	if err := CleanIPTables(true); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}

	if fake.hasChain(utiliptables.TableNAT, "KUBE-PORTALS-HOST") {
		t.Fatal("KUBE-PORTALS-HOST was still present after cleanup")
	}
	if fake.hasChain(utiliptables.TableNAT, "KUBE-PORTALS-CONTAINER") {
		t.Fatal("KUBE-PORTALS-CONTAINER was still present after cleanup")
	}
	if fake.hasChain(utiliptables.TableNAT, "TUNNEL-PORT") {
		t.Fatal("TUNNEL-PORT was still present after cleanup")
	}
	if fake.hasChain(utiliptables.TableFilter, "KUBE-FIREWALL") {
		t.Fatal("KUBE-FIREWALL was still present after cleanup")
	}
	if fake.hasChain(utiliptables.TableMangle, "KUBE-IPTABLES-HINT") {
		t.Fatal("KUBE-IPTABLES-HINT was still present after cleanup")
	}

	for _, rule := range fake.rules(utiliptables.TableNAT, utiliptables.ChainPrerouting) {
		if strings.Contains(strings.Join(rule, " "), "KUBE-PORTALS-CONTAINER") {
			t.Fatal("PREROUTING still jumps to KUBE-PORTALS-CONTAINER")
		}
	}
	for _, rule := range fake.rules(utiliptables.TableNAT, utiliptables.ChainOutput) {
		joined := strings.Join(rule, " ")
		if strings.Contains(joined, "KUBE-PORTALS-HOST") || strings.Contains(joined, "TUNNEL-PORT") {
			t.Fatalf("OUTPUT still jumps to a KubeEdge chain: %q", joined)
		}
	}
}

func TestCleanIPTablesKeepsHostRules(t *testing.T) {
	fake := newFakeIPTables()
	seedEdgeNodeRules(fake)
	fake.addRule(utiliptables.TableNAT, "MYCHAIN", "-j", "OTHERCHAIN")
	fake.addRule(utiliptables.TableNAT, "OTHERCHAIN", "-j", "RETURN")
	withFakeIPTables(t, fake)

	if err := CleanIPTables(true); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}

	if got := fake.rules(utiliptables.TableNAT, "MYCHAIN"); len(got) != 1 || strings.Join(got[0], " ") != "-j OTHERCHAIN" {
		t.Fatalf("unrelated MYCHAIN was changed: %#v", got)
	}
	if got := fake.rules(utiliptables.TableNAT, "OTHERCHAIN"); len(got) != 1 || strings.Join(got[0], " ") != "-j RETURN" {
		t.Fatalf("unrelated OTHERCHAIN was changed: %#v", got)
	}

	rules := fake.rules(utiliptables.TableNAT, utiliptables.ChainPostrouting)
	if len(rules) != 1 || strings.Join(rules[0], " ") != "-s 10.0.0.0/8 -j MASQUERADE" {
		t.Fatalf("host MASQUERADE rule was changed: %#v", rules)
	}
	if !fake.hasChain(utiliptables.TableNAT, utiliptables.ChainPostrouting) {
		t.Fatal("built-in POSTROUTING chain was removed")
	}
}

func TestCleanIPTablesWhenChainsAreAlreadyGone(t *testing.T) {
	fake := newFakeIPTables()
	fake.addChain(utiliptables.TableNAT, utiliptables.ChainPrerouting)
	withFakeIPTables(t, fake)

	if err := CleanIPTables(true); err != nil {
		t.Fatalf("cleanup failed when KubeEdge chains were already gone: %v", err)
	}
	if err := CleanIPTables(true); err != nil {
		t.Fatalf("running cleanup a second time failed: %v", err)
	}
}

func TestCleanIPTablesWhenIPTablesAbsent(t *testing.T) {
	fake := newFakeIPTables()
	fake.present = false
	seedEdgeNodeRules(fake)
	withFakeIPTables(t, fake)

	if err := CleanIPTables(true); err != nil {
		t.Fatalf("cleanup returned an error when iptables was missing: %v", err)
	}
	if !fake.hasChain(utiliptables.TableNAT, "KUBE-PORTALS-HOST") {
		t.Fatal("cleanup changed rules even though iptables was missing")
	}
}

func TestCleanIPTablesSaveError(t *testing.T) {
	fake := newFakeIPTables()
	fake.saveErr = fmt.Errorf("iptables-save failed")
	withFakeIPTables(t, fake)

	if err := CleanIPTables(true); err == nil {
		t.Fatal("cleanup did not return the iptables-save error")
	}
}

func TestCleanIPTablesCloudRemovesTunnelPort(t *testing.T) {
	fake := newFakeIPTables()
	seedEdgeNodeRules(fake)
	seedKubeProxyRules(fake)
	fake.addRule(utiliptables.TableNAT, "KUBE-SERVICES", "-j", "TUNNEL-PORT")
	withFakeIPTables(t, fake)

	if err := CleanIPTables(false); err != nil {
		t.Fatalf("cloud cleanup failed: %v", err)
	}
	if fake.hasChain(utiliptables.TableNAT, "TUNNEL-PORT") {
		t.Fatal("TUNNEL-PORT was still present after cloud cleanup")
	}
	if !fake.hasChain(utiliptables.TableNAT, "KUBE-PORTALS-HOST") {
		t.Fatal("cloud cleanup removed EdgeMesh proxy chains")
	}
	for i := 0; i < len(kubeProxyChains)-1; i++ {
		rules := fake.rules(utiliptables.TableNAT, kubeProxyChains[i])
		want := "-j " + string(kubeProxyChains[i+1])
		if len(rules) != 1 || strings.Join(rules[0], " ") != want {
			t.Fatalf("%s rules after cloud cleanup = %#v, want %q", kubeProxyChains[i], rules, want)
		}
	}
	if !fake.hasChain(utiliptables.TableNAT, kubeProxyChains[len(kubeProxyChains)-1]) {
		t.Fatal("cloud cleanup removed KUBE-MARK-MASQ")
	}
}

func TestCleanIPTablesRemovesChainedRules(t *testing.T) {
	for _, protocol := range []utiliptables.Protocol{utiliptables.ProtocolIPv4, utiliptables.ProtocolIPv6} {
		t.Run(string(protocol), func(t *testing.T) {
			// Repeat because map order decides which chain is cleaned first.
			for i := 0; i < 20; i++ {
				fake := newFakeIPTables()
				fake.protocol = protocol
				seedEdgeNodeRules(fake)
				seedKubeProxyRules(fake)
				withFakeIPTables(t, fake)

				if err := CleanIPTables(true); err != nil {
					t.Fatalf("cleanup failed: %v", err)
				}
				for _, chain := range kubeProxyChains {
					if fake.hasChain(utiliptables.TableNAT, chain) {
						t.Fatalf("%s was still present after cleanup", chain)
					}
				}
				if rules := fake.rules(utiliptables.TableNAT, utiliptables.ChainPrerouting); len(rules) != 0 {
					t.Fatalf("PREROUTING still has rules: %#v", rules)
				}
			}
		})
	}
}

func TestCleanIPTablesRemovesGotoRules(t *testing.T) {
	for _, flag := range []string{"-g", "--goto"} {
		t.Run(flag, func(t *testing.T) {
			fake := newFakeIPTables()
			seedEdgeNodeRules(fake)
			fake.addRule(utiliptables.TableFilter, "MYCHAIN", flag, "KUBE-FIREWALL")
			fake.addRule(utiliptables.TableFilter, "MYCHAIN", "-j", "ACCEPT")
			withFakeIPTables(t, fake)

			if err := CleanIPTables(true); err != nil {
				t.Fatalf("cleanup failed: %v", err)
			}
			if fake.hasChain(utiliptables.TableFilter, "KUBE-FIREWALL") {
				t.Fatal("KUBE-FIREWALL was still present after cleanup")
			}
			if !fake.hasChain(utiliptables.TableFilter, "MYCHAIN") {
				t.Fatal("MYCHAIN was removed by cleanup")
			}
			rules := fake.rules(utiliptables.TableFilter, "MYCHAIN")
			if len(rules) != 1 || strings.Join(rules[0], " ") != "-j ACCEPT" {
				t.Fatalf("MYCHAIN rules after cleanup = %#v, want only the ACCEPT rule", rules)
			}
		})
	}
}
