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

	"k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/klog/v2"
	utiliptables "k8s.io/kubernetes/pkg/util/iptables"
	utilexec "k8s.io/utils/exec"
)

const tunnelPortChain utiliptables.Chain = "TUNNEL-PORT"

var iptablesTables = []utiliptables.Table{
	utiliptables.TableNAT,
	utiliptables.TableFilter,
	utiliptables.TableMangle,
}

var newIPTablesClients = func() []utiliptables.Interface {
	exec := utilexec.New()
	return []utiliptables.Interface{
		utiliptables.New(exec, utiliptables.ProtocolIPv4),
		utiliptables.New(exec, utiliptables.ProtocolIPv6),
	}
}

// CleanIPTables removes iptables rules that KubeEdge left on the node.
// Edge reset also clears EdgeMesh and edged chains. Cloud reset clears the
// TUNNEL-PORT chain. If iptables is missing, cleanup returns without error.
func CleanIPTables(isEdgeNode bool) error {
	var errs []error
	for _, ipt := range newIPTablesClients() {
		if !ipt.Present() {
			klog.V(2).Infof("iptables is not available for %s, skipping cleanup", ipt.Protocol())
			continue
		}
		if err := cleanIPTablesForClient(ipt, isEdgeNode); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.NewAggregate(errs)
}

func cleanIPTablesForClient(ipt utiliptables.Interface, isEdgeNode bool) error {
	var errs []error
	for _, table := range iptablesTables {
		if err := cleanIPTablesTable(ipt, table, isEdgeNode); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.NewAggregate(errs)
}

func cleanIPTablesTable(ipt utiliptables.Interface, table utiliptables.Table, isEdgeNode bool) error {
	var buf bytes.Buffer
	if err := ipt.SaveInto(table, &buf); err != nil {
		return fmt.Errorf("failed to save iptables table %s: %w", table, err)
	}

	chains, rules := parseIPTablesSave(buf.Bytes())
	var errs []error

	// Remove jumps from host chains first so the KubeEdge chains can be deleted.
	for _, rule := range rules {
		if !shouldCleanChain(rule.jump, isEdgeNode) {
			continue
		}
		if shouldCleanChain(rule.chain, isEdgeNode) {
			continue
		}
		if err := ipt.DeleteRule(table, rule.chain, rule.args...); err != nil && !utiliptables.IsNotFoundError(err) {
			errs = append(errs, fmt.Errorf("failed to delete iptables rule in %s/%s: %w", table, rule.chain, err))
		}
	}

	// Flush all selected chains before deleting any of them. iptables refuses
	// to delete a chain while another chain still jumps to it.
	var flushed []utiliptables.Chain
	for chain := range chains {
		if !shouldCleanChain(chain, isEdgeNode) {
			continue
		}
		if err := ipt.FlushChain(table, chain); err != nil && !utiliptables.IsNotFoundError(err) {
			errs = append(errs, fmt.Errorf("failed to flush iptables chain %s/%s: %w", table, chain, err))
			continue
		}
		flushed = append(flushed, chain)
	}
	for _, chain := range flushed {
		if err := ipt.DeleteChain(table, chain); err != nil && !utiliptables.IsNotFoundError(err) {
			errs = append(errs, fmt.Errorf("failed to delete iptables chain %s/%s: %w", table, chain, err))
		}
	}
	return errors.NewAggregate(errs)
}

func shouldCleanChain(chain utiliptables.Chain, isEdgeNode bool) bool {
	if chain == "" {
		return false
	}
	if chain == tunnelPortChain {
		return true
	}
	if !isEdgeNode {
		return false
	}
	name := string(chain)
	return strings.HasPrefix(name, "KUBE-")
}

type iptablesRule struct {
	chain utiliptables.Chain
	args  []string
	jump  utiliptables.Chain
}

func parseIPTablesSave(data []byte) (map[utiliptables.Chain]struct{}, []iptablesRule) {
	chains := make(map[utiliptables.Chain]struct{})
	var rules []iptablesRule

	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "*") || line == "COMMIT" {
			continue
		}
		if strings.HasPrefix(line, ":") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			chains[utiliptables.Chain(strings.TrimPrefix(fields[0], ":"))] = struct{}{}
			continue
		}
		if !strings.HasPrefix(line, "-A ") {
			continue
		}
		fields := splitIPTablesArgs(strings.TrimPrefix(line, "-A "))
		if len(fields) == 0 {
			continue
		}
		rule := iptablesRule{
			chain: utiliptables.Chain(fields[0]),
			args:  fields[1:],
			jump:  jumpTarget(fields[1:]),
		}
		rules = append(rules, rule)
	}
	return chains, rules
}

func jumpTarget(args []string) utiliptables.Chain {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-j" || args[i] == "--jump" || args[i] == "-g" || args[i] == "--goto" {
			return utiliptables.Chain(args[i+1])
		}
	}
	return ""
}

func splitIPTablesArgs(s string) []string {
	var args []string
	var b strings.Builder
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			inQuote = !inQuote
		case (c == ' ' || c == '\t') && !inQuote:
			if b.Len() > 0 {
				args = append(args, b.String())
				b.Reset()
			}
		default:
			b.WriteByte(c)
		}
	}
	if b.Len() > 0 {
		args = append(args, b.String())
	}
	return args
}
