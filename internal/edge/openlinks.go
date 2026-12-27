package edge

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// openLinksPath answers the control plane's question about which links a
// workspace has open right now, for its dashboard. The edge is the only one that
// knows, so asking it can't give an old answer. It takes the same secret the edge
// sends when it checks a token.
//
//	GET /internal/open-links?workspace_id=<id>  →  {"links":[{"name","host"}]}
const openLinksPath = "/internal/open-links"

type openLink struct {
	Name string `json:"name"`
	Host string `json:"host"`
}

func (e *Edge) handleOpenLinks(w http.ResponseWriter, r *http.Request) {
	if !bearerTokenOK(r, e.hostnames.secret) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	links := e.openLinks(r.URL.Query().Get("workspace_id"))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string][]openLink{"links": links})
}

func (e *Edge) openLinks(workspaceID string) []openLink {
	links := []openLink{}
	if workspaceID == "" {
		return links
	}
	e.mu.RLock()
	for host, route := range e.routes {
		if host == route.primary && route.session.workspaceKey == "id:"+workspaceID {
			links = append(links, openLink{Name: route.name, Host: host})
		}
	}
	e.mu.RUnlock()
	slices.SortFunc(links, func(a, b openLink) int { return strings.Compare(a.Host, b.Host) })
	return links
}
