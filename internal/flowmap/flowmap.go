// Package flowmap draws the proxy's traffic as a flow (Sankey) diagram in
// SVG: calling hosts on the left, their user agents in the middle and the
// GitHub endpoints they reached on the right. Ribbon width is the number of
// requests and ribbon colour the calling host; busy flows carry moving dots.
//
// The output is plain SVG with no scripts or external references, so it can
// be shown in an <img>, or inlined in a page (every class is prefixed with
// "gapm-" so its styles do not leak into the page).
package flowmap

import (
	"bytes"
	"fmt"
	"html"
	"math"
	"sort"
	"strings"
	"unicode/utf8"
)

// Flow is the traffic from one source, through one agent, to one destination.
type Flow struct {
	Source      string `json:"source"`
	Agent       string `json:"agent"`
	Destination string `json:"destination"`
	Requests    int64  `json:"requests"`
	Errors      int64  `json:"errors"`
}

// Options controls the drawing.
type Options struct {
	Title    string // heading, e.g. "GitHub API traffic"
	Subtitle string // e.g. "last 24 hours · 1,234 requests"
	// Theme is "light", "dark" or "auto" (follows prefers-color-scheme).
	Theme string
	// Width of the drawing in px (default 980).
	Width int
	// Most nodes per column before the rest fold into "other"
	// (defaults 7 sources, 8 agents, 10 destinations).
	MaxSources, MaxAgents, MaxDestinations int
	// Animate adds dots moving along the busiest flows.
	Animate bool
	// Transparent leaves out the background, for pages that supply their own.
	Transparent bool
}

// Other is the label of the folded long tail of a column.
const Other = "other"

// NoUserAgent labels requests sent without a User-Agent header.
const NoUserAgent = "(no user agent)"

// AgentName reduces a User-Agent header to its product name:
// "gstraccini-bot/2.3.1 (+https://…)" → "gstraccini-bot".
func AgentName(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return NoUserAgent
	}
	if i := strings.IndexAny(ua, "/ ("); i > 0 {
		ua = ua[:i]
	}
	return truncate(ua, 40)
}

// Destination reduces a normalised route to the endpoint family shown on the
// map: "/repos/{owner}/{repo}/pulls/{id}" → "/repos/*/pulls",
// "/orgs/{org}/members" → "/orgs/*/members", "/user/repos" → "/user".
func Destination(route string) string {
	segs := strings.Split(strings.Trim(route, "/"), "/")
	if len(segs) == 0 || segs[0] == "" {
		return "/"
	}
	switch {
	case segs[0] == "repos" && len(segs) >= 4:
		return "/repos/*/" + segs[3]
	case segs[0] == "repos":
		return "/repos/*"
	case (segs[0] == "orgs" || segs[0] == "users" || segs[0] == "enterprises") && len(segs) >= 3:
		return "/" + segs[0] + "/*/" + segs[2]
	case segs[0] == "orgs" || segs[0] == "users" || segs[0] == "enterprises":
		return "/" + segs[0] + "/*"
	}
	return "/" + segs[0]
}

// ShortHost keeps the first label of a host name ("node1.example.com" →
// "node1") and leaves IP addresses and single labels alone.
func ShortHost(name string) string {
	if strings.Count(name, ".") == 3 && strings.Trim(name, "0123456789.") == "" {
		return name // IPv4
	}
	if strings.Contains(name, ":") {
		return name // IPv6
	}
	if i := strings.Index(name, "."); i > 0 {
		return name[:i]
	}
	return name
}

// ── palette ──────────────────────────────────────────────────────────────

// Categorical slots in fixed order (validated for adjacent CVD separation in
// both modes); a source keeps its slot by rank and "other" is always grey.
var (
	seriesLight = []string{"#257de0", "#f47230", "#00b894", "#f2a600", "#ee7fac", "#008a17", "#6a4ce2"}
	seriesDark  = []string{"#338ced", "#e76624", "#00a888", "#d28e05", "#e24d8b", "#0aac23", "#9887ef"}
)

const (
	otherLight = "#9c9c9c"
	otherDark  = "#6e6e6e"
)

// ── layout ───────────────────────────────────────────────────────────────

type node struct {
	name     string
	col      int
	value    int64
	errors   int64
	y, h     float64
	slot     int // colour slot (sources only); -1 for other
	outOff   float64
	inOff    float64
	position int
}

type link struct {
	src, agent, dst *node
	requests        int64
	errors          int64
	// ribbon thickness and offsets at each end of both segments
	w                   float64
	sy, ayIn, ayOut, dy float64
}

const (
	nodeW     = 10.0
	nodeGap   = 12.0
	top       = 92.0
	bottomPad = 44.0
	minSlot   = 30.0  // px kept per node for its label
	bandH     = 340.0 // px the full request total spans in each column
)

// Render draws the flows as an SVG document.
func Render(flows []Flow, o Options) []byte {
	if o.Width <= 0 {
		o.Width = 980
	}
	if o.MaxSources <= 0 {
		o.MaxSources = len(seriesLight)
	}
	if o.MaxSources > len(seriesLight) {
		o.MaxSources = len(seriesLight) // never cycle colours: the rest folds into "other"
	}
	if o.MaxAgents <= 0 {
		o.MaxAgents = 8
	}
	if o.MaxDestinations <= 0 {
		o.MaxDestinations = 10
	}
	if o.Theme != "light" && o.Theme != "dark" {
		o.Theme = "auto"
	}

	flows = fold(flows, o)
	var total, totalErr int64
	for _, f := range flows {
		total += f.Requests
		totalErr += f.Errors
	}

	cols := [3]map[string]*node{{}, {}, {}}
	get := func(col int, name string) *node {
		n := cols[col][name]
		if n == nil {
			n = &node{name: name, col: col, slot: -1}
			cols[col][name] = n
		}
		return n
	}
	links := make([]*link, 0, len(flows))
	for _, f := range flows {
		if f.Requests <= 0 {
			continue
		}
		l := &link{src: get(0, f.Source), agent: get(1, f.Agent), dst: get(2, f.Destination), requests: f.Requests, errors: f.Errors}
		for _, n := range []*node{l.src, l.agent, l.dst} {
			n.value += f.Requests
			n.errors += f.Errors
		}
		links = append(links, l)
	}

	ordered := [3][]*node{}
	for c := range cols {
		for _, n := range cols[c] {
			ordered[c] = append(ordered[c], n)
		}
		sort.Slice(ordered[c], func(i, j int) bool { return less(ordered[c][i], ordered[c][j]) })
		for i, n := range ordered[c] {
			n.position = i
		}
	}
	slot := 0
	for _, n := range ordered[0] {
		if n.name != Other {
			n.slot = slot
			slot++
		}
	}

	width := float64(o.Width)
	colX := [3]float64{width * 0.17, width * 0.49, width * 0.79}

	// One scale for every column (each column carries the same total); a node
	// keeps at least minSlot px so its two label lines never collide, and the
	// drawing grows to fit the tallest column.
	scale := 0.0
	if total > 0 {
		scale = bandH / float64(total)
	}
	plotH := 180.0
	for c := range ordered {
		used := 0.0
		for _, n := range ordered[c] {
			n.h = math.Max(2, float64(n.value)*scale)
			used += math.Max(n.h, minSlot) + nodeGap
		}
		plotH = math.Max(plotH, used-nodeGap)
	}
	for c := range ordered {
		used := -nodeGap
		for _, n := range ordered[c] {
			used += math.Max(n.h, minSlot) + nodeGap
		}
		y := top + (plotH-used)/2
		for _, n := range ordered[c] {
			slotH := math.Max(n.h, minSlot)
			n.y = y + (slotH-n.h)/2
			y += slotH + nodeGap
		}
	}
	height := top + plotH + bottomPad

	// Stack ribbons at each node end so they do not cross needlessly.
	for _, l := range links {
		l.w = math.Max(1, float64(l.requests)*scale)
	}
	stack := func(key func(*link) (int, int), off func(*link) *float64, end func(*link) *node, set func(*link, float64)) {
		sorted := append([]*link(nil), links...)
		sort.SliceStable(sorted, func(i, j int) bool {
			a1, a2 := key(sorted[i])
			b1, b2 := key(sorted[j])
			if a1 != b1 {
				return a1 < b1
			}
			return a2 < b2
		})
		for _, l := range sorted {
			p := off(l)
			set(l, end(l).y+*p+l.w/2)
			*p += float64(l.requests) * scale
		}
	}
	stack(func(l *link) (int, int) { return l.agent.position, l.dst.position },
		func(l *link) *float64 { return &l.src.outOff }, func(l *link) *node { return l.src },
		func(l *link, v float64) { l.sy = v })
	stack(func(l *link) (int, int) { return l.src.position, l.dst.position },
		func(l *link) *float64 { return &l.agent.inOff }, func(l *link) *node { return l.agent },
		func(l *link, v float64) { l.ayIn = v })
	stack(func(l *link) (int, int) { return l.dst.position, l.src.position },
		func(l *link) *float64 { return &l.agent.outOff }, func(l *link) *node { return l.agent },
		func(l *link, v float64) { l.ayOut = v })
	stack(func(l *link) (int, int) { return l.agent.position, l.src.position },
		func(l *link) *float64 { return &l.dst.inOff }, func(l *link) *node { return l.dst },
		func(l *link, v float64) { l.dy = v })

	var b bytes.Buffer
	desc := fmt.Sprintf("%s requests from %d hosts through %d user agents to %d endpoint groups",
		thousands(total), len(ordered[0]), len(ordered[1]), len(ordered[2]))
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" class="gapm gapm-%s" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f" role="img" aria-labelledby="gapm-title gapm-desc" font-family="system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif">`,
		o.Theme, width, height, width, height)
	fmt.Fprintf(&b, `<title id="gapm-title">%s</title><desc id="gapm-desc">%s</desc>`, esc(o.Title), esc(desc))
	b.WriteString(styles())
	if !o.Transparent {
		fmt.Fprintf(&b, `<rect class="gapm-bg" width="%.0f" height="%.0f" rx="8"/>`, width, height)
	}

	fmt.Fprintf(&b, `<text class="gapm-h1" x="16" y="28">%s</text>`, esc(o.Title))
	if o.Subtitle != "" {
		fmt.Fprintf(&b, `<text class="gapm-t2" x="16" y="48">%s</text>`, esc(o.Subtitle))
	}
	heads := [3]struct {
		text, anchor string
		x            float64
	}{
		{"Calling host", "end", colX[0] - 8},
		{"User agent", "start", colX[1] + nodeW + 8},
		{"GitHub endpoint", "start", colX[2] + nodeW + 8},
	}
	for _, h := range heads {
		fmt.Fprintf(&b, `<text class="gapm-head" x="%.1f" y="76" text-anchor="%s">%s</text>`, h.x, h.anchor, h.text)
	}

	if total == 0 {
		fmt.Fprintf(&b, `<text class="gapm-t2" x="%.1f" y="%.1f" text-anchor="middle">No requests in this period</text>`, width/2, top+plotH/2)
		b.WriteString(`</svg>`)
		return b.Bytes()
	}

	// Ribbons, widest last so thin flows are not hidden under them.
	sort.SliceStable(links, func(i, j int) bool { return links[i].requests < links[j].requests })
	b.WriteString(`<g class="gapm-links">`)
	for _, l := range links {
		x0, x1 := colX[0]+nodeW, colX[1]
		x2, x3 := colX[1]+nodeW, colX[2]
		fmt.Fprintf(&b, `<g class="gapm-flow gapm-s%s"><title>%s → %s → %s: %s</title>`,
			slotClass(l.src.slot), esc(l.src.name), esc(l.agent.name), esc(l.dst.name), esc(counts(l.requests, l.errors)))
		fmt.Fprintf(&b, `<path class="gapm-ribbon" d="%s" stroke-width="%.2f"/>`, curve(x0, l.sy, x1, l.ayIn), l.w)
		fmt.Fprintf(&b, `<path class="gapm-ribbon" d="%s" stroke-width="%.2f"/>`, curve(x2, l.ayOut, x3, l.dy), l.w)
		b.WriteString(`</g>`)
	}
	b.WriteString(`</g>`)

	if o.Animate {
		b.WriteString(`<g class="gapm-dots" aria-hidden="true">`)
		for _, l := range links {
			share := float64(l.requests) / float64(total)
			if share < 0.02 {
				continue
			}
			path := curve(colX[0]+nodeW, l.sy, colX[1], l.ayIn) +
				fmt.Sprintf(" L%.1f %.1f ", colX[1]+nodeW, l.ayOut) +
				strings.TrimPrefix(curve(colX[1]+nodeW, l.ayOut, colX[2], l.dy), fmt.Sprintf("M%.1f %.1f ", colX[1]+nodeW, l.ayOut))
			dur := 9 - 6*math.Min(1, share*2) // busier flows move faster
			dots := 1 + int(math.Min(2, share*6))
			for i := range dots {
				fmt.Fprintf(&b, `<circle class="gapm-dot gapm-s%s" r="3"><animateMotion dur="%.1fs" begin="-%.2fs" repeatCount="indefinite" path="%s"/></circle>`,
					slotClass(l.src.slot), dur, dur*float64(i)/float64(dots), path)
			}
		}
		b.WriteString(`</g>`)
	}

	// Nodes and their labels.
	for c, col := range ordered {
		for _, n := range col {
			cls := "gapm-node"
			if c == 0 {
				cls += " gapm-s" + slotClass(n.slot)
			}
			fmt.Fprintf(&b, `<g><title>%s: %s</title><rect class="%s" x="%.1f" y="%.1f" width="%.0f" height="%.1f" rx="2"/>`,
				esc(n.name), esc(counts(n.value, n.errors)), cls, colX[c], n.y, nodeW, n.h)
			x, anchor := colX[c]+nodeW+8, "start"
			if c == 0 {
				x, anchor = colX[c]-8, "end"
			}
			cy := n.y + n.h/2
			label := n.name
			if c == 0 {
				label = ShortHost(label)
			}
			fmt.Fprintf(&b, `<text class="gapm-t1 gapm-halo" x="%.1f" y="%.1f" text-anchor="%s">%s</text>`, x, cy-2, anchor, esc(truncate(label, 28)))
			fmt.Fprintf(&b, `<text class="gapm-t2 gapm-halo" x="%.1f" y="%.1f" text-anchor="%s">%s</text>`, x, cy+12, anchor, esc(shortCounts(n.value, n.errors)))
			b.WriteString(`</g>`)
		}
	}

	errShare := ""
	if totalErr > 0 {
		errShare = fmt.Sprintf(" · ⚠ = 5%% or more errors (4xx/5xx) · overall %s errors", pct(totalErr, total))
	}
	fmt.Fprintf(&b, `<text class="gapm-t2" x="16" y="%.1f">Ribbon width = requests · colour = calling host · hover a ribbon or bar for details%s</text>`,
		height-16, esc(errShare))
	b.WriteString(`</svg>`)
	return b.Bytes()
}

// fold keeps the busiest nodes of each column and merges the rest into "other".
func fold(flows []Flow, o Options) []Flow {
	keep := func(field func(Flow) string, limit int) map[string]bool {
		sum := map[string]int64{}
		for _, f := range flows {
			sum[field(f)] += f.Requests
		}
		names := make([]string, 0, len(sum))
		for n := range sum {
			names = append(names, n)
		}
		sort.Slice(names, func(i, j int) bool {
			if sum[names[i]] != sum[names[j]] {
				return sum[names[i]] > sum[names[j]]
			}
			return names[i] < names[j]
		})
		if len(names) > limit {
			names = names[:limit-1] // one row goes to "other"
		}
		out := map[string]bool{}
		for _, n := range names {
			out[n] = true
		}
		return out
	}
	src := keep(func(f Flow) string { return f.Source }, o.MaxSources)
	agt := keep(func(f Flow) string { return f.Agent }, o.MaxAgents)
	dst := keep(func(f Flow) string { return f.Destination }, o.MaxDestinations)

	type key struct{ s, a, d string }
	merged := map[key]*Flow{}
	var order []key
	for _, f := range flows {
		if !src[f.Source] {
			f.Source = Other
		}
		if !agt[f.Agent] {
			f.Agent = Other
		}
		if !dst[f.Destination] {
			f.Destination = Other
		}
		k := key{f.Source, f.Agent, f.Destination}
		if m := merged[k]; m != nil {
			m.Requests += f.Requests
			m.Errors += f.Errors
			continue
		}
		c := f
		merged[k] = &c
		order = append(order, k)
	}
	out := make([]Flow, 0, len(order))
	for _, k := range order {
		out = append(out, *merged[k])
	}
	return out
}

func less(a, b *node) bool {
	if (a.name == Other) != (b.name == Other) {
		return b.name == Other // "other" always last
	}
	if a.value != b.value {
		return a.value > b.value
	}
	return a.name < b.name
}

func curve(x0, y0, x1, y1 float64) string {
	mx := (x0 + x1) / 2
	return fmt.Sprintf("M%.1f %.1f C%.1f %.1f %.1f %.1f %.1f %.1f", x0, y0, mx, y0, mx, y1, x1, y1)
}

func slotClass(slot int) string {
	if slot < 0 {
		return "o"
	}
	return fmt.Sprint(slot + 1)
}

func styles() string {
	var vars strings.Builder
	block := func(series []string, other, t1, t2, halo, node string) string {
		var s strings.Builder
		fmt.Fprintf(&s, "--gapm-t1:%s;--gapm-t2:%s;--gapm-halo:%s;--gapm-node:%s;--gapm-so:%s;", t1, t2, halo, node, other)
		for i, c := range series {
			fmt.Fprintf(&s, "--gapm-s%d:%s;", i+1, c)
		}
		return s.String()
	}
	light := block(seriesLight, otherLight, "#191919", "#5c5c5c", "#ffffff", "#5c5c5c")
	dark := block(seriesDark, otherDark, "#efefef", "#a8a8a8", "#191919", "#a8a8a8")
	fmt.Fprintf(&vars, ".gapm-light,.gapm-auto{%s}.gapm-dark{%s}@media (prefers-color-scheme: dark){.gapm-auto{%s}}", light, dark, dark)

	var series strings.Builder
	for i := range seriesLight {
		fmt.Fprintf(&series, ".gapm-s%d{--gapm-c:var(--gapm-s%d)}", i+1, i+1)
	}
	series.WriteString(".gapm-so{--gapm-c:var(--gapm-so)}")

	return `<style>` + vars.String() + series.String() +
		`.gapm-bg{fill:var(--gapm-halo)}` +
		`.gapm text{font-size:12px;fill:var(--gapm-t1)}` +
		`.gapm .gapm-h1{font-size:16px;font-weight:600}` +
		`.gapm .gapm-head{font-size:11px;font-weight:600;letter-spacing:.04em;text-transform:uppercase;fill:var(--gapm-t2)}` +
		`.gapm .gapm-t2{font-size:11px;fill:var(--gapm-t2)}` +
		`.gapm .gapm-halo{paint-order:stroke;stroke:var(--gapm-halo);stroke-width:3px;stroke-linejoin:round}` +
		`.gapm-ribbon{fill:none;stroke:var(--gapm-c);stroke-opacity:.38;transition:stroke-opacity .15s}` +
		`.gapm-flow:hover .gapm-ribbon{stroke-opacity:.8}` +
		`.gapm-node{fill:var(--gapm-node)}.gapm-node.gapm-s1,.gapm-node.gapm-s2,.gapm-node.gapm-s3,.gapm-node.gapm-s4,.gapm-node.gapm-s5,.gapm-node.gapm-s6,.gapm-node.gapm-s7,.gapm-node.gapm-so{fill:var(--gapm-c)}` +
		`.gapm-dot{fill:var(--gapm-c);stroke:var(--gapm-halo);stroke-width:1.5px}` +
		`@media (prefers-reduced-motion: reduce){.gapm-dots{display:none}}` +
		`</style>`
}

// ── text helpers ─────────────────────────────────────────────────────────

func esc(s string) string { return html.EscapeString(s) }

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func thousands(n int64) string {
	s := fmt.Sprint(n)
	if n < 0 {
		return "-" + thousands(-n)
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func pct(part, whole int64) string {
	if whole == 0 {
		return "0%"
	}
	p := float64(part) * 100 / float64(whole)
	if p < 10 {
		return fmt.Sprintf("%.1f%%", p)
	}
	return fmt.Sprintf("%.0f%%", p)
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func counts(requests, errors int64) string {
	return fmt.Sprintf("%s %s, %s %s (%s)", thousands(requests), plural(requests, "request", "requests"),
		thousands(errors), plural(errors, "error", "errors"), pct(errors, requests))
}

func shortCounts(requests, errors int64) string {
	s := thousands(requests) + " req"
	if errors > 0 {
		s += " · " + pct(errors, requests) + " err"
		if errors*20 >= requests {
			s = "⚠ " + s
		}
	}
	return s
}
