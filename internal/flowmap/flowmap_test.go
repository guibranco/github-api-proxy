package flowmap

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestAgentName(t *testing.T) {
	cases := map[string]string{
		"gstraccini-bot/2.3.1 (+https://bot.straccini.com)": "gstraccini-bot",
		"Go-http-client/1.1":              "Go-http-client",
		"curl/8.5.0":                      "curl",
		"Mozilla/5.0 (X11; Linux x86_64)": "Mozilla",
		"projects-monitor (PHP)":          "projects-monitor",
		"":                                NoUserAgent,
		"   ":                             NoUserAgent,
	}
	for in, want := range cases {
		if got := AgentName(in); got != want {
			t.Errorf("AgentName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDestination(t *testing.T) {
	cases := map[string]string{
		"/repos/{owner}/{repo}/pulls/{id}":       "/repos/*/pulls",
		"/repos/{owner}/{repo}":                  "/repos/*",
		"/orgs/{org}/members":                    "/orgs/*/members",
		"/orgs/{org}":                            "/orgs/*",
		"/users/{username}/repos":                "/users/*/repos",
		"/user/repos":                            "/user",
		"/graphql":                               "/graphql",
		"/rate_limit":                            "/rate_limit",
		"/":                                      "/",
		"":                                       "/",
		"/search/issues":                         "/search",
		"/repos/{owner}/{repo}/contents/{+path}": "/repos/*/contents",
	}
	for in, want := range cases {
		if got := Destination(in); got != want {
			t.Errorf("Destination(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShortHost(t *testing.T) {
	cases := map[string]string{
		"node1.example.com": "node1",
		"192.0.2.10":        "192.0.2.10",
		"2603:c020::1":      "2603:c020::1",
		"localhost":         "localhost",
	}
	for in, want := range cases {
		if got := ShortHost(in); got != want {
			t.Errorf("ShortHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func sample() []Flow {
	return []Flow{
		{"node1.example.com", "gstraccini-bot", "/repos/*/pulls", 900, 12},
		{"node1.example.com", "gstraccini-bot", "/repos/*/issues", 400, 0},
		{"node2.example.com", "projects-monitor", "/graphql", 300, 30},
		{"192.0.2.99", "curl", "/rate_limit", 5, 0},
		{"localhost", "Go-http-client", "/user", 50, 1},
	}
}

func TestRenderIsWellFormedSVG(t *testing.T) {
	out := Render(sample(), Options{Title: "GitHub API traffic", Subtitle: "last 24 hours", Animate: true})
	dec := xml.NewDecoder(bytes.NewReader(out))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("not well-formed XML: %v", err)
		}
	}
	s := string(out)
	for _, want := range []string{`<svg xmlns="http://www.w3.org/2000/svg"`, "gapm-auto", "node1", "gstraccini-bot", "/repos/*/pulls", "<animateMotion", "⚠"} {
		if !strings.Contains(s, want) {
			t.Errorf("output is missing %q", want)
		}
	}
	for _, banned := range []string{"<script", "href=", "onload", "onclick"} {
		if strings.Contains(strings.ToLower(s), banned) {
			t.Errorf("output must not contain %q", banned)
		}
	}
}

func TestRenderEscapesLabels(t *testing.T) {
	flows := []Flow{{`<script>alert(1)</script>`, `ua"><img onerror=x>`, "/x", 10, 0}}
	s := string(Render(flows, Options{Title: "t"}))
	if strings.Contains(s, "<script>") || strings.Contains(s, "<img") {
		t.Fatalf("labels are not escaped:\n%s", s)
	}
}

func TestRenderEmpty(t *testing.T) {
	s := string(Render(nil, Options{Title: "t", Theme: "dark"}))
	if !strings.Contains(s, "No requests in this period") || !strings.Contains(s, "gapm-dark") {
		t.Fatalf("unexpected empty output:\n%s", s)
	}
}

func TestFoldKeepsColumnsWithinLimits(t *testing.T) {
	var flows []Flow
	for i := range 20 {
		flows = append(flows, Flow{fmt.Sprintf("host%d", i), fmt.Sprintf("agent%d", i), fmt.Sprintf("/d%d", i), int64(100 - i), 0})
	}
	out := fold(flows, Options{MaxSources: 7, MaxAgents: 8, MaxDestinations: 10})
	seen := [3]map[string]bool{{}, {}, {}}
	var total int64
	for _, f := range out {
		seen[0][f.Source], seen[1][f.Agent], seen[2][f.Destination] = true, true, true
		total += f.Requests
	}
	if len(seen[0]) != 7 || len(seen[1]) != 8 || len(seen[2]) != 10 {
		t.Errorf("columns = %d/%d/%d, want 7/8/10", len(seen[0]), len(seen[1]), len(seen[2]))
	}
	if !seen[0][Other] || !seen[0]["host0"] {
		t.Error("expected the busiest host and an other row")
	}
	var want int64
	for _, f := range flows {
		want += f.Requests
	}
	if total != want {
		t.Errorf("folding lost requests: %d, want %d", total, want)
	}
}

func TestSourceColoursFollowRankAndOtherIsGrey(t *testing.T) {
	s := string(Render(sample(), Options{Title: "t", MaxSources: 3}))
	if !strings.Contains(s, "gapm-node gapm-s1") || !strings.Contains(s, "gapm-node gapm-so") {
		t.Fatal("expected slot 1 for the busiest host and grey for other")
	}
	if strings.Contains(s, "gapm-node gapm-s3") {
		t.Fatal("with MaxSources 3, only two named hosts plus other should be drawn")
	}
}
