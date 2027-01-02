package firecracker

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
)

// Part slot rules: doctor, as root, compares every rule of the bridge table
// and the WARDEN-FC chains with the rules setupSteps makes for the slots
// present, their owner and the default route, in setup's order.

// chainRules is one iptables or ip6tables chain setup makes, with its rules
// in setup's form (the arguments after the chain's name).
type chainRules struct {
	tool, table, chain string
	rules              []string
}

func (c chainRules) where() string { return c.tool + " " + c.table + " " + c.chain }

// hookJump is a jump setup inserts first in a hook.
type hookJump struct{ tool, table, hook, chain string }

// nftChainWant is a chain of the bridge table: its definition and rules.
type nftChainWant struct {
	name, typ, hook, prio, policy string
	rules                         []string
}

// ruleSet is every rule setup makes, read from its steps.
type ruleSet struct {
	chains []chainRules
	jumps  []hookJump
	nft    []nftChainWant
}

// rulesOf reads the rules a command list makes. Deletions and flushes are
// setup's clean-up, and make nothing.
func rulesOf(steps []step) ruleSet {
	var rs ruleSet
	for _, st := range steps {
		switch st.args[0] {
		case "iptables", "ip6tables":
			rs.addIptables(st.args)
		case "nft":
			rs.addNft(st.args)
		}
	}
	return rs
}

// chain is the chain setup makes in tool's table, added when first named.
func (rs *ruleSet) chain(tool, table, name string) *chainRules {
	for i := range rs.chains {
		if c := &rs.chains[i]; c.tool == tool && c.table == table && c.chain == name {
			return c
		}
	}
	rs.chains = append(rs.chains, chainRules{tool: tool, table: table, chain: name})
	return &rs.chains[len(rs.chains)-1]
}

// addIptables reads an iptables or ip6tables step: a chain made, a rule
// appended or a jump inserted.
func (rs *ruleSet) addIptables(a []string) {
	tool, rest, table := a[0], a[1:], "filter"
	if len(rest) > 0 && rest[0] == "-w" {
		rest = rest[1:]
	}
	if len(rest) > 1 && rest[0] == "-t" {
		table, rest = rest[1], rest[2:]
	}
	switch {
	case len(rest) >= 2 && rest[0] == "-N":
		rs.chain(tool, table, rest[1])
	case len(rest) >= 2 && rest[0] == "-A":
		c := rs.chain(tool, table, rest[1])
		c.rules = append(c.rules, strings.Join(rest[2:], " "))
	case len(rest) >= 3 && rest[0] == "-I":
		rs.jumps = append(rs.jumps, hookJump{tool, table, rest[1], rest[len(rest)-1]})
	}
}

// addNft reads an nft step on the bridge table: a chain or a rule added.
func (rs *ruleSet) addNft(a []string) {
	if len(a) < 6 || a[1] != "add" || a[3] != "bridge" || a[4] != nftTable {
		return
	}
	switch a[2] {
	case "chain":
		c := nftChainWant{name: a[5]}
		fields := map[string]*string{"type": &c.typ, "hook": &c.hook, "priority": &c.prio,
			"policy": &c.policy}
		for i := 6; i+1 < len(a); i++ {
			if f, ok := fields[a[i]]; ok {
				*f = strings.TrimSuffix(a[i+1], ";")
			}
		}
		rs.nft = append(rs.nft, c)
	case "rule":
		for i := range rs.nft {
			if rs.nft[i].name == a[5] {
				rs.nft[i].rules = append(rs.nft[i].rules, strings.Join(a[6:], " "))
			}
		}
	}
}

// canonRule is an iptables rule in a form that compares setup's arguments
// with what `iptables -S` lists, legacy or nft: its options sorted, the
// protocol modules -S adds left out, a bare address given its /32 or /128,
// and a comma list sorted (-S lists --ctstate RELATED,ESTABLISHED).
func canonRule(rule string) string {
	f := strings.Fields(rule)
	var items []string
	for i := 0; i < len(f); {
		j := i + 1
		if f[i] == "!" && j < len(f) {
			j++
		}
		for j < len(f) && !strings.HasPrefix(f[j], "-") && f[j] != "!" {
			j++
		}
		if item, keep := canonItem(slices.Clone(f[i:j])); keep {
			items = append(items, item)
		}
		i = j
	}
	slices.Sort(items)
	return strings.Join(items, " ")
}

// canonItem is one option and its values in canonRule's form; keep is false
// for a protocol module -S adds.
func canonItem(item []string) (string, bool) {
	key := item[0]
	if key == "!" && len(item) > 1 {
		key = item[1]
	}
	if key == "-m" && len(item) == 2 && slices.Contains([]string{"tcp", "udp", "icmp"},
		item[1]) {
		return "", false
	}
	for k := 1; k < len(item); k++ {
		v := item[k]
		switch {
		case (key == "-s" || key == "-d") && strings.Contains(v, ":") &&
			!strings.Contains(v, "/"):
			v += "/128"
		case (key == "-s" || key == "-d") && !strings.Contains(v, "/"):
			v += "/32"
		}
		if strings.Contains(v, ",") {
			parts := strings.Split(v, ",")
			slices.Sort(parts)
			v = strings.Join(parts, ",")
		}
		item[k] = v
	}
	return strings.Join(item, " "), true
}

// listedRules are the -A lines of `iptables -S <chain>`, each after the
// chain's name.
func listedRules(out, chain string) []string {
	var rules []string
	for _, l := range strings.Split(out, "\n") {
		if r, ok := strings.CutPrefix(strings.TrimSpace(l), "-A "+chain+" "); ok {
			rules = append(rules, r)
		}
	}
	return rules
}

// diffRules compares a chain's rules with setup's, each list in its own
// form, canon making them comparable; prefix is how a rule is shown.
func diffRules(where, prefix string, want, got []string,
	canon func(string) string) []string {
	var out []string
	left := map[string]int{}
	for _, g := range got {
		left[canon(g)]++
	}
	for _, w := range want {
		if c := canon(w); left[c] > 0 {
			left[c]--
		} else {
			out = append(out, fmt.Sprintf("%s: missing rule %s%s", where, prefix, w))
		}
	}
	for _, g := range got {
		if c := canon(g); left[c] > 0 {
			left[c]--
			out = append(out, fmt.Sprintf("%s: rule %s%s setup does not make", where,
				prefix, g))
		}
	}
	if len(out) == 0 {
		for i := range want {
			if canon(want[i]) != canon(got[i]) {
				return []string{fmt.Sprintf(
					"%s: rules not in setup's order, from %s%s",
					where, prefix, got[i])}
			}
		}
	}
	return out
}

// firstRule is the first -A line of `iptables -S <chain>`.
func firstRule(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "-A ") {
			return l
		}
	}
	return ""
}

// nftDoc is the part of `nft -j list table` the comparison reads.
type nftDoc struct {
	Nftables []struct {
		Chain *struct {
			Name   string `json:"name"`
			Type   string `json:"type"`
			Hook   string `json:"hook"`
			Prio   int    `json:"prio"`
			Policy string `json:"policy"`
		} `json:"chain"`
		Rule *struct {
			Chain string            `json:"chain"`
			Expr  []json.RawMessage `json:"expr"`
		} `json:"rule"`
	} `json:"nftables"`
}

// nftRuleText is an nft JSON rule in setup's words ("iifname wfc0r oifname
// wfc0g accept"); an expression setup never writes is kept as its JSON, so
// it matches no rule of setup's.
func nftRuleText(expr []json.RawMessage) string {
	var words []string
	for _, raw := range expr {
		var e struct {
			Match *struct {
				Op   string `json:"op"`
				Left struct {
					Meta *struct {
						Key string `json:"key"`
					} `json:"meta"`
				} `json:"left"`
				Right json.RawMessage `json:"right"`
			} `json:"match"`
		}
		var verdict map[string]json.RawMessage
		_ = json.Unmarshal(raw, &verdict)
		_, accept := verdict["accept"]
		_, drop := verdict["drop"]
		var right string
		switch {
		case len(verdict) == 1 && accept:
			words = append(words, "accept")
		case len(verdict) == 1 && drop:
			words = append(words, "drop")
		case json.Unmarshal(raw, &e) == nil && e.Match != nil && e.Match.Op == "==" &&
			e.Match.Left.Meta != nil && json.Unmarshal(e.Match.Right, &right) == nil:
			words = append(words, e.Match.Left.Meta.Key, right)
		default:
			words = append(words, string(raw))
		}
	}
	return strings.Join(words, " ")
}

// diffNft compares the bridge table, as `nft -j list table` gives it, with
// setup's chains.
func diffNft(out string, want []nftChainWant) []string {
	where := "nft bridge " + nftTable
	var doc nftDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return []string{fmt.Sprintf("%s: cannot read the table: %v", where, err)}
	}
	var problems []string
	got := map[string][]string{}
	seen := map[string]bool{}
	for _, e := range doc.Nftables {
		if c := e.Chain; c != nil {
			seen[c.Name] = true
			if p := diffNftChain(where, c.Name, c.Type, c.Hook, c.Prio, c.Policy,
				want); p != "" {
				problems = append(problems, p)
			}
		}
		if r := e.Rule; r != nil {
			got[r.Chain] = append(got[r.Chain], nftRuleText(r.Expr))
		}
	}
	for _, w := range want {
		if !seen[w.name] {
			problems = append(problems, fmt.Sprintf("%s: missing chain %s", where,
				w.name))
			continue
		}
		problems = append(problems, diffRules(where+" "+w.name, "", w.rules, got[w.name],
			func(s string) string { return s })...)
	}
	return problems
}

// diffNftChain compares a chain of the bridge table with setup's of that
// name: "" when they match.
func diffNftChain(where, name, typ, hook string, prio int, policy string,
	want []nftChainWant) string {
	i := slices.IndexFunc(want, func(w nftChainWant) bool { return w.name == name })
	if i < 0 {
		return fmt.Sprintf("%s: chain %s setup does not make", where, name)
	}
	w := want[i]
	if typ == w.typ && hook == w.hook && strconv.Itoa(prio) == w.prio &&
		policy == w.policy {
		return ""
	}
	return fmt.Sprintf("%s %s: chain is type %s hook %s priority %d policy %s, "+
		"setup makes type %s hook %s priority %s policy %s", where, name, typ, hook,
		prio, policy, w.typ, w.hook, w.prio, w.policy)
}

// slotsPresent counts the slots setup made, from slot 0 up to the first
// missing one, and their owner (slot 0's upstream TAP's).
func slotsPresent(h host) (n, uid int, err error) {
	for n < MaxSlots && h.exists(netDir+Slot(n).UpstreamTap()) {
		n++
	}
	if n == 0 {
		return 0, 0, driver.Fixable(setupFix, "no firecracker slots are present")
	}
	b, err := h.readFile(netDir + Slot(0).UpstreamTap() + "/owner")
	if err == nil {
		uid, err = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if err != nil {
		return 0, 0, fmt.Errorf("reading the slots' owner: %w", err)
	}
	return n, uid, nil
}

// checkRules is part slot rules, as root: every rule of the bridge table and
// the WARDEN-FC chains is the one setupSteps makes for the slots present,
// their owner and the default route, in setup's order, and each jump is the
// first rule of its hook.
func checkRules(h host) error {
	n, uid, err := slotsPresent(h)
	if err != nil {
		return err
	}
	up, mtu, err := uplinkParams(h)
	if err != nil {
		return err
	}
	rs := rulesOf(setupSteps(setupParams{slots: n, uid: uid, uplink: up,
		uplinkMTU: mtu}))
	var problems []string
	if out, err := h.output([]string{"nft", "-j", "list", "table", "bridge",
		nftTable}); err != nil {
		problems = append(problems, "nft bridge "+nftTable+": missing table")
	} else {
		problems = append(problems, diffNft(out, rs.nft)...)
	}
	for _, c := range rs.chains {
		out, err := h.output([]string{c.tool, "-w", "-t", c.table, "-S", c.chain})
		if err != nil {
			problems = append(problems, c.where()+": missing chain")
			continue
		}
		problems = append(problems, diffRules(c.where(), "-A "+c.chain+" ", c.rules,
			listedRules(out, c.chain), canonRule)...)
	}
	for _, j := range rs.jumps {
		out, err := h.output([]string{j.tool, "-w", "-t", j.table, "-S", j.hook})
		if err != nil || firstRule(out) != "-A "+j.hook+" -j "+j.chain {
			problems = append(problems, fmt.Sprintf("%s %s %s: %s's jump is not the "+
				"first rule of %s %s", j.tool, j.table, j.hook, j.chain, j.table,
				j.hook))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	what := problems[0]
	if len(problems) > 1 {
		what += fmt.Sprintf(" (and %d more)", len(problems)-1)
	}
	return driver.Fixable(setupFix, "%s", what)
}
