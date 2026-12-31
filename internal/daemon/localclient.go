package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/naming"
	"github.com/dynamismlabs/beamd/internal/proto"
)

// LocalClient is an HTTP client over a unix domain socket — the
// "talk to the agent" side of the CLI.
type LocalClient struct {
	socket string
	http   *http.Client
}

func NewLocalClient(socketPath string) *LocalClient {
	return &LocalClient{
		socket: socketPath,
		http: &http.Client{
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socketPath)
				},
			},
			Timeout: 30 * time.Second,
		},
	}
}

// Socket is the path of the agent this client talks to.
func (c *LocalClient) Socket() string { return c.socket }

func (c *LocalClient) Ping(ctx context.Context) (*HealthzResponse, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/healthz", nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("daemon /healthz returned %s", resp.Status)
	}
	var out HealthzResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Open brings a local port up as a public tunnel via the agent and
// returns the resolved tunnel identity. A non-empty scope pins the request:
// the agent refuses (409) if its session is connected to a different org.
func (c *LocalClient) Open(ctx context.Context, port int, name, scope string) (*OpenResponse, error) {
	return c.open(ctx, OpenRequest{Port: port, Name: name, Scope: scope})
}

func (c *LocalClient) open(ctx context.Context, open OpenRequest) (*OpenResponse, error) {
	body, _ := json.Marshal(open)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/open", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, decodeErr(resp)
	}
	var out OpenResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OpenNamed is Open for a name nobody chose. If another app on this computer or
// in the organization has it, the link gets the spare name instead. A port that
// already has its link keeps that one, under its old default name too.
func (c *LocalClient) OpenNamed(ctx context.Context, open OpenRequest, spare string) (*OpenResponse, error) {
	as := func(name string) (*OpenResponse, error) {
		open.Name = name
		return c.open(ctx, open)
	}
	name, port := open.Name, open.Port
	if spare == "" {
		return as(name)
	}
	items, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	taken := false
	for _, it := range items {
		if it.Port == port && (it.Name == name || it.Name == spare || it.Name == naming.LabelFromPort(port)) {
			return as(it.Name)
		}
		// The project's app may have moved to another port. Its link moves along.
		taken = taken || (it.Name == name && AppAnswers(it.Port))
	}
	if taken {
		return as(spare)
	}
	resp, err := as(name)
	if IsNameTaken(err) {
		return as(spare)
	}
	return resp, err
}

// IsNameTaken reports whether the edge refused a link because another one has
// its name.
func IsNameTaken(err error) bool {
	return err != nil && strings.Contains(err.Error(), proto.CodeNameTaken+": ")
}

// AppAnswers reports whether something listens on a local port.
func AppAnswers(port int) bool {
	conn, err := client.DialApp(500*time.Millisecond, port)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// Close removes (closes) the named tunnel and reports whether it was
// present. A missing name is not an error (the call is idempotent).
// NB: this closes a *tunnel* by name — it does not release the
// LocalClient itself (which owns no persistent connection).
func (c *LocalClient) Close(ctx context.Context, name string) (bool, error) {
	body, _ := json.Marshal(CloseRequest{Name: name})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/close", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, decodeErr(resp)
	}
	var out CloseResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	return out.Removed, nil
}

// Shutdown asks the agent to stop. The agent replies then exits, so the
// HTTP round-trip may error as the connection drops mid-response — that's
// still a successful shutdown, so callers treat any result as best-effort
// and poll IsRunning to confirm the socket has freed.
func (c *LocalClient) Shutdown(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/shutdown", nil)
	resp, err := c.http.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err
}

func (c *LocalClient) List(ctx context.Context) ([]ListItem, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/list", nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, decodeErr(resp)
	}
	var out []ListItem
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// ErrNoVisits means the process is older than `beamd logs`.
var ErrNoVisits = errors.New("no visits from this version")

// Visits returns the visits that came in after the one numbered after.
func (c *LocalClient) Visits(ctx context.Context, after int) ([]Visit, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/visits?after="+strconv.Itoa(after), nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoVisits
	}
	if resp.StatusCode != http.StatusOK {
		return nil, decodeErr(resp)
	}
	var out []Visit
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func decodeErr(resp *http.Response) error {
	var e ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&e); err == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	return fmt.Errorf("daemon returned %s", resp.Status)
}

// Spawn starts an agent as a detached background process of its own. extraEnv is
// added to the caller's environment.
func Spawn(executable string, args, extraEnv []string) error {
	cmd := exec.Command(executable, args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn agent: %w", err)
	}
	// We deliberately don't Wait: the agent should outlive the CLI.
	return nil
}

// WaitRunning waits up to 5 seconds for an agent that was just started, or until
// gaveUp says that it won't.
func WaitRunning(ctx context.Context, socketPath string, gaveUp func() bool) error {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _ := probe(socketPath, 200*time.Millisecond); ok {
			return nil
		}
		if gaveUp() {
			return errors.New("agent gave up")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("agent did not start within 5s")
}

// IsRunning reports whether an agent is currently listening on
// socketPath, without spawning one. Used by read-only / teardown
// commands (list, down, status) that must not start an agent just to
// answer.
func IsRunning(socketPath string) bool {
	ok, _ := probe(socketPath, 200*time.Millisecond)
	return ok
}

func probe(socketPath string, timeout time.Duration) (bool, error) {
	d := net.Dialer{Timeout: timeout}
	c, err := d.Dial("unix", socketPath)
	if err != nil {
		return false, err
	}
	_ = c.Close()
	return true, nil
}
