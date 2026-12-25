package backend

import (
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/policy"
	"errors"
	"slices"
	"strings"
)

var selectGroup = errors.New("无法唯一确定选点组，请在 groups 中指定要管理的 Selector 名称")
var emptyCandidates = errors.New("候选范围内没有可选节点，请重新选择或恢复全部")

// Only directly selectable leaf proxies can be probed or assigned. A
// provider entry alone does not make the node reachable from a selector.
func nodeProxy(name string, p *Proxy) bool {
	if p == nil || !control.ValidName(name) || len(p.All) > 0 {
		return false
	}
	switch strings.ToLower(p.Type) {
	case "", "selector", "urltest", "fallback", "loadbalance", "direct", "reject", "rejectdrop", "reject-drop", "compatible", "pass", "dns", "relay":
		return false
	}
	return true
}

func (c Config) discover(p map[string]*Proxy) (string, error) {
	var choices []string
	for g, x := range p {
		if !control.ValidName(g) || x == nil || x.Type != "Selector" || x.Now == "" || !slices.Contains(x.All, x.Now) ||
			slices.ContainsFunc(c.Exits, func(slot Slot) bool { return slot.Group == g }) {
			continue
		}
		if slices.ContainsFunc(x.All, func(n string) bool { return nodeProxy(n, p[n]) }) {
			choices = append(choices, g)
		}
	}
	// GLOBAL often mirrors the same nodes. Prefer its active selector,
	// or the sole non-GLOBAL selector. Never guess by size or map order.
	if global := p["GLOBAL"]; global != nil && global.Type == "Selector" {
		if active := p[global.Now]; active != nil && active.Type == "Selector" {
			if global.Now == "GLOBAL" || !slices.Contains(global.All, global.Now) || !slices.Contains(choices, global.Now) {
				return "", selectGroup
			}
			return global.Now, nil
		}
		if len(choices) == 2 && slices.Contains(choices, "GLOBAL") {
			for _, g := range choices {
				if g != "GLOBAL" {
					return g, nil
				}
			}
		}
	}
	if len(choices) == 1 {
		return choices[0], nil
	}
	return "", selectGroup
}

func inventory(c Config, p map[string]*Proxy) (Inventory, error) {
	if len(c.Groups) == 0 {
		g, err := c.discover(p)
		if err != nil {
			return Inventory{}, err
		}
		c.Groups = []string{g}
	}
	return selectorInventory(c, p, true)
}

func selectorInventory(c Config, p map[string]*Proxy, follow bool) (Inventory, error) {
	i := Inventory{Proxies: p, Groups: c.Groups, Choices: map[string]string{}, Names: []string{}}
	allowed := map[string]int{}
	writers := 0
	for _, g := range c.Groups {
		x := p[g]
		if x == nil || x.Type != "Selector" || x.Now == "" || !slices.Contains(x.All, x.Now) || leaf(p, g) == "" {
			return i, errors.New("受管组无有效选择")
		}
		i.Choices[g] = x.Now
		// apply preserves references to managed groups. A follower need
		// not duplicate the terminal selector's list of proxies.
		if follow && slices.Contains(c.Groups, x.Now) {
			continue
		}
		writers++
		seen := map[string]bool{}
		for _, n := range x.All {
			if !seen[n] {
				allowed[n]++
				seen[n] = true
			}
		}
	}
	if writers == 0 {
		return i, errors.New("受管组循环引用")
	}
	for n, count := range allowed {
		if count == writers && nodeProxy(n, p[n]) && (c.re == nil || c.re.MatchString(n)) && (c.exclude == nil || !c.exclude.MatchString(n)) {
			i.Names = append(i.Names, n)
		}
	}
	slices.Sort(i.Names)
	i.Current = leaf(p, c.Groups[0])
	i.available = i.Names
	i.metadata = make([]control.PoolMeta, len(i.available))
	for k, name := range i.available {
		region, source := policy.Region(name), provider(name, p[name])
		if region == "" {
			region = "ZZ"
		}
		if !control.ValidName(source) {
			source = ""
		}
		i.metadata[k] = control.PoolMeta{Region: region, Source: source}
	}
	i.Revision = hash([]any{i.Choices, i.Current, i.Groups, i.available, i.metadata})
	return i, nil
}

func (s *State) scope() control.Pool {
	if s.Candidates == nil {
		return control.Pool{Mode: "all", Names: []string{}}
	}
	return *s.Candidates
}

// Exact picks are independent of the category filters. Exceptions always
// reverse the mode, even if the same name was also selected explicitly.
func accepts(pool control.Pool, name string, meta control.PoolMeta) bool {
	if pool.Mode == "all" {
		return true
	}
	include := pool.Mode == "include"
	if slices.Contains(pool.Exceptions, name) {
		return !include
	}
	if slices.Contains(pool.Names, name) {
		return include
	}
	active, hits := 0, 0
	count := func(values []string, matched bool) {
		if len(values) > 0 {
			active++
			if matched {
				hits++
			}
		}
	}
	count(pool.Regions, slices.Contains(pool.Regions, meta.Region))
	count(pool.Sources, slices.Contains(pool.Sources, meta.Source))
	if len(pool.Keywords) > 0 {
		lower := strings.ToLower(name)
		count(pool.Keywords, slices.ContainsFunc(pool.Keywords, func(word string) bool {
			return strings.Contains(lower, strings.ToLower(word))
		}))
	}
	matched := hits > 0 && (!pool.MatchAll || hits == active)
	return matched == include
}

func (i Inventory) permits(name string, pool control.Pool) bool {
	k, found := slices.BinarySearch(i.available, name)
	return found && accepts(pool, name, i.metadata[k])
}

func (i Inventory) filtered(pool control.Pool) []string {
	if pool.Mode == "all" {
		return i.available
	}
	out := make([]string, 0, len(i.available))
	for k, n := range i.available {
		if accepts(pool, n, i.metadata[k]) {
			out = append(out, n)
		}
	}
	return out
}

func (s *State) setPool(i Inventory, p *control.Pool) error {
	if p == nil || !p.Valid() {
		return rejected
	}
	old := s.scope()
	known := func(values, previous []string, exists func(string) bool) bool {
		for _, v := range values {
			if !exists(v) && !(p.Mode == old.Mode && slices.Contains(previous, v)) {
				return false
			}
		}
		return true
	}
	node := func(n string) bool { _, ok := slices.BinarySearch(i.available, n); return ok }
	region := func(r string) bool {
		return slices.ContainsFunc(i.metadata, func(m control.PoolMeta) bool { return m.Region == r })
	}
	source := func(v string) bool {
		return slices.ContainsFunc(i.metadata, func(m control.PoolMeta) bool { return m.Source == v })
	}
	if !known(p.Names, old.Names, node) || !known(p.Exceptions, old.Exceptions, node) ||
		!known(p.Regions, old.Regions, region) || !known(p.Sources, old.Sources, source) {
		return changed
	}
	if p.Mode != "all" && len(i.filtered(*p)) == 0 {
		return emptyCandidates
	}
	s.Candidates = p
	s.clear()
	s.Pool, s.PoolAt, s.Rotation = []string{}, 0, 0
	return nil
}
