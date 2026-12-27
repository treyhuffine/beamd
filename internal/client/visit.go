package client

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"time"
)

// Visit is one request that came in over a link and the app's answer.
type Visit struct {
	At     time.Time `json:"at"`
	Name   string    `json:"name"`
	Method string    `json:"method"` // "WS" for a WebSocket
	Path   string    `json:"path"`   // without the query, which can hold secrets
	Status int       `json:"status"`
	Millis int64     `json:"ms"` // until the app started to answer

	part bool // a script, style, image or font a page loaded
}

// maxHead is how much of a message is looked at for the end of its headers.
const maxHead = 64 << 10

// watcher reports the visit that one stream carries. The edge opens a stream per
// request, so there is exactly one.
type watcher struct {
	name    string
	report  func(Visit)
	request chan Visit
}

func newWatcher(name string, report func(Visit)) *watcher {
	if report == nil {
		return nil
	}
	return &watcher{name: name, report: report, request: make(chan Visit, 1)}
}

// copyRequest and copyResponse are io.Copy, with an eye on the headers.
func (w *watcher) copyRequest(app io.Writer, visitor io.Reader) error {
	if w != nil {
		if done, err := copyHead(app, visitor, w.onRequest); done || err != nil {
			return err
		}
	}
	_, err := io.Copy(app, visitor)
	return err
}

func (w *watcher) copyResponse(visitor io.Writer, app io.Reader) error {
	if w != nil {
		if done, err := copyHead(visitor, app, w.onResponse); done || err != nil {
			return err
		}
	}
	_, err := io.Copy(visitor, app)
	return err
}

// noApp reports a request that found no app on the port.
func (w *watcher) noApp(visitor io.Reader) {
	if w == nil {
		return
	}
	_, _ = copyHead(io.Discard, visitor, w.onRequest)
	w.answered(http.StatusBadGateway)
}

func (w *watcher) onRequest(head []byte) {
	r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(head)))
	if err != nil {
		return
	}
	v := Visit{At: time.Now(), Name: w.name, Method: r.Method, Path: r.URL.EscapedPath()}
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "script", "style", "image", "font", "audio", "video", "track", "manifest", "worker":
		v.part = true
	}
	w.request <- v
}

func (w *watcher) onResponse(head []byte) {
	r, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(head)), nil)
	if err != nil {
		return
	}
	w.answered(r.StatusCode)
}

// answered reports the request that came in, unless it only loaded a part of a
// page and went fine: one page can bring hundreds of those.
func (w *watcher) answered(status int) {
	select {
	case v := <-w.request:
		if v.part && status < http.StatusBadRequest {
			return
		}
		if status == http.StatusSwitchingProtocols {
			v.Method = "WS"
		}
		v.Status, v.Millis = status, time.Since(v.At).Milliseconds()
		w.report(v)
	default:
	}
}

// copyHead copies a message up to the end of its headers and shows those to
// onHead. It does that before passing on their last bytes, so the request is
// known by the time an app can answer it. ended means there was nothing more.
func copyHead(dst io.Writer, src io.Reader, onHead func([]byte)) (ended bool, err error) {
	head, buf := []byte(nil), make([]byte, 4<<10)
	for len(head) < maxHead {
		n, readErr := src.Read(buf)
		head = append(head, buf[:n]...)
		// An app can send notes such as 103 Early Hints before its answer.
		for isInterim(head) {
			_, rest, ok := bytes.Cut(head, []byte("\r\n\r\n"))
			if !ok {
				break
			}
			head = rest
		}
		complete := !isInterim(head) && bytes.Contains(head, []byte("\r\n\r\n"))
		if complete {
			onHead(head)
		}
		if _, err := dst.Write(buf[:n]); err != nil {
			return false, err
		}
		switch {
		case readErr == io.EOF:
			return true, nil
		case readErr != nil:
			return false, readErr
		case complete:
			return false, nil
		}
	}
	return false, nil // longer than any real headers, so let it pass
}

// isInterim reports whether head starts with a 1xx response other than 101,
// which is final.
func isInterim(head []byte) bool {
	const start = "HTTP/1.1 1"
	return bytes.HasPrefix(head, []byte(start)) && !bytes.HasPrefix(head, []byte(start+"01"))
}
