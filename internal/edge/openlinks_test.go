package edge

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dynamismlabs/beamd/internal/config"
)

func TestOpenLinks(t *testing.T) {
	e := New(&config.Server{BaseDomain: "beamd.test", URLShape: "hyphen"}, "", nil, nil)
	ask := func(host, secret, workspace string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://"+host+openLinksPath+"?workspace_id="+workspace, nil)
		if secret != "" {
			r.Header.Set("Authorization", "Bearer "+secret)
		}
		w := httptest.NewRecorder()
		e.handler(w, r)
		return w
	}

	// A self-hosted edge has no control plane, so it has no such page.
	if w := ask("beamd.test", "", "acme-id"); w.Code != http.StatusNotFound {
		t.Errorf("without a control plane: %d", w.Code)
	}

	e.SetHostnamesEndpoint("https://control.test/hostnames", "s3cret")
	acme := &Session{workspaceKey: "id:acme-id"}
	other := &Session{workspaceKey: "id:other-id"}
	e.routes["web-acme.beamd.test"] = &Route{session: acme, name: "web", primary: "web-acme.beamd.test"}
	e.routes["web-oldname.beamd.test"] = &Route{session: acme, name: "web", primary: "web-acme.beamd.test"}
	e.routes["api-acme.beamd.test"] = &Route{session: acme, name: "api", primary: "api-acme.beamd.test"}
	e.routes["web-other.beamd.test"] = &Route{session: other, name: "web", primary: "web-other.beamd.test"}

	const want = `{"links":[{"name":"api","host":"api-acme.beamd.test"},{"name":"web","host":"web-acme.beamd.test"}]}` + "\n"
	if w := ask("beamd.test", "s3cret", "acme-id"); w.Code != http.StatusOK || w.Body.String() != want {
		t.Errorf("acme's links: %d %s", w.Code, w.Body)
	}
	for _, workspace := range []string{"", "nobody"} {
		if w := ask("beamd.test", "s3cret", workspace); w.Body.String() != `{"links":[]}`+"\n" {
			t.Errorf("links of %q: %s", workspace, w.Body)
		}
	}
	for _, secret := range []string{"", "wrong"} {
		if w := ask("beamd.test", secret, "acme-id"); w.Code != http.StatusUnauthorized {
			t.Errorf("with secret %q: %d %s", secret, w.Code, w.Body)
		}
	}
	// On a link's own host the path belongs to the app behind it.
	if w := ask("gone-acme.beamd.test", "s3cret", "acme-id"); w.Code == http.StatusOK {
		t.Errorf("on a tunnel's host: %d %s", w.Code, w.Body)
	}
}
