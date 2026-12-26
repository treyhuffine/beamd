package edge

import (
	"html/template"
	"net/http"
	"strings"
)

// The two answers the edge gives in place of an app are read by people more
// often than by programs: someone opened a link and the app behind it isn't
// there. In a browser they get a page that says what's wrong and who can fix it.
// Everything else keeps the short text and JSON it always got.

type errorPage struct {
	Title, Visitor, Owner string
	Host                  string
}

var (
	appNotAnswering = errorPage{
		Title:   "The app behind this link isn't answering",
		Visitor: "The link itself works. The app it leads to isn't running right now, so there's nothing to show.",
		Owner:   "If it's your link, start your app on the port you opened, then reload this page.",
	}
	linkNotOpen = errorPage{
		Title:   "Nothing is open at this link",
		Visitor: "It may have been closed, or the address has a typo. If someone sent it to you, ask them to open it again.",
		Owner:   "If it's your link, open it again from the computer your app runs on.",
	}
)

var errorPageTemplate = template.Must(template.New("error").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}}</title>
<style>
:root { color-scheme: light dark; --bg: #fff; --text: #18181b; --quiet: #52525b }
@media (prefers-color-scheme: dark) { :root { --bg: #09090b; --text: #fafafa; --quiet: #a1a1aa } }
body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: var(--bg); color: var(--text); font: 16px/1.6 ui-sans-serif, system-ui, sans-serif }
main { max-width: 30rem; padding: 2rem 1.5rem }
h1 { margin: 0 0 .75rem; font-size: 1.375rem; line-height: 1.3; font-weight: 600 }
p { margin: 0 0 .75rem; color: var(--quiet) }
code { font: .875rem ui-monospace, monospace; color: var(--text); overflow-wrap: anywhere }
</style>
</head>
<body>
<main>
<h1>{{.Title}}</h1>
<p><code>{{.Host}}</code></p>
<p>{{.Visitor}}</p>
<p>{{.Owner}}</p>
</main>
</body>
</html>
`))

// writeErrorPage answers a browser that's opening a page. It reports false, and
// writes nothing, for any other client.
func writeErrorPage(w http.ResponseWriter, r *http.Request, status int, page errorPage, host string) bool {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		!strings.Contains(r.Header.Get("Accept"), "text/html") {
		return false
	}
	page.Host = host
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_ = errorPageTemplate.Execute(w, page)
	}
	return true
}
