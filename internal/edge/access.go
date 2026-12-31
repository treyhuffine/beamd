package edge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"time"

	"github.com/dynamismlabs/beamd/internal/auth"
	"github.com/dynamismlabs/beamd/internal/config"
	"github.com/dynamismlabs/beamd/internal/proto"
	"github.com/dynamismlabs/beamd/internal/tunnel"
)

// defaultRecheckInterval is how often a live session's credential is checked
// again. It is also about how long a revoked key keeps its tunnels.
const defaultRecheckInterval = time.Minute

// SetRecheckInterval overrides how often live sessions are re-checked. Must be
// called before Serve. Useful for tests.
func (e *Edge) SetRecheckInterval(d time.Duration) { e.recheckInterval = d }

// recheckAccess asks again, for as long as the session lives, whether its
// credential is still good. Only a definite rejection ends the session. When
// the check itself fails the tunnels stay up and it tries again next time.
func (e *Edge) recheckAccess(ctx context.Context, rechecker auth.Rechecker, sess *Session, token string) {
	// Start at a random point in the interval: after an edge restart every
	// client connects at once, and their checks shouldn't stay in step.
	timer := time.NewTimer(rand.N(e.recheckInterval) + 1)
	defer timer.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-sess.transport.Done():
			return
		case <-timer.C:
		}

		grant, err := rechecker.Recheck(ctx, token, sess.slug)
		if ctx.Err() != nil {
			return
		}
		e.metrics.recordRecheck(err)
		switch {
		case err == nil:
			if failing {
				slog.Info("session: credential check working again", "slug", sess.slug, "session_id", sess.id)
			}
			failing = false
			e.setTunnelLimit(sess, grant)
			sess.setNotice(grant.Notice)
		case errors.Is(err, auth.ErrRejected):
			slog.Info("session: access ended", "slug", sess.slug, "session_id", sess.id)
			e.endAccess(sess, err)
			return
		default:
			if !failing {
				slog.Warn("session: credential check failed; keeping tunnels up",
					"slug", sess.slug, "session_id", sess.id, "err", err.Error())
			}
			failing = true
		}
		// ±10% keeps sessions from drifting into step.
		timer.Reset(e.recheckInterval*9/10 + rand.N(e.recheckInterval/5+1))
	}
}

// setTunnelLimit applies a grant's tunnel limit to a session. Tunnels already
// open stay open when the limit drops below them.
func (e *Edge) setTunnelLimit(sess *Session, grant auth.Grant) {
	limit := grant.MaxTunnels
	if limit <= 0 {
		limit = max(e.cfg.MaxTunnelsPerToken, 0)
		if limit <= 0 && e.cfg.Hosted() {
			limit = config.HostedFallbackMaxTunnels
		}
	}
	if old := sess.tunnelLimit.Swap(int64(limit)); old != 0 && old != int64(limit) {
		slog.Info("session: tunnel limit changed", "slug", sess.slug, "session_id", sess.id, "from", old, "to", limit)
	}
}

// setNotice keeps what the user should know, for the reply to their next link.
// It also tells them right away when that appears or no longer applies. A notice
// that only changes its numbers isn't news.
func (sess *Session) setNotice(notice string) {
	old, _ := sess.notice.Swap(notice).(string)
	if sess.takesNotices && (old == "") != (notice == "") {
		_ = sess.send(&proto.Notice{Type: proto.TypeNotice, Message: notice})
	}
}

func (e *Edge) capacityHint(setting string) string {
	if e.cfg.Hosted() {
		return e.dashboardHint()
	}
	if setting == "max_tunnels_per_token" {
		return ". The server operator can set max_tunnels_per_token to 0 for unlimited tunnels"
	}
	if setting == "max_sessions_per_workspace" && e.cfg.MaxSessionsPerWorkspace == e.cfg.MaxSessionsTotal {
		setting = "max_sessions_total"
	}
	return ". The server operator can raise " + setting + " if memory allows"
}

// endAccess tells the client why it is being disconnected, then disconnects it.
// The reason goes out twice because over QUIC the close can overtake the
// message, and over TCP the close carries no reason.
func (e *Edge) endAccess(sess *Session, err error) {
	message := fmt.Sprintf(
		"access to %s ended: the API key or login was revoked, the workspace is paused, or your access was removed%s",
		workspaceName(sess.slug), e.dashboardHint())
	if refusal := (*auth.Refusal)(nil); errors.As(err, &refusal) {
		message = refusal.Reason
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = sess.sendFinalContext(ctx, &proto.Error{
		Type: proto.TypeError, Code: proto.CodeAccessEnded, Message: message,
	})
	_ = sess.transport.CloseWithError(tunnel.CloseAuth, message)
}

// refusal turns a failed credential check into what the connecting client is
// told.
func (e *Edge) refusal(err error, scope string) (code, message string, closeCode tunnel.ErrorCode) {
	if !errors.Is(err, auth.ErrRejected) {
		return proto.CodeAuthUnavailable,
			"the edge couldn't check your credentials right now, which is usually temporary. Try again in a minute",
			tunnel.CloseUnavailable
	}
	_, remote := e.tokens.(auth.Rechecker)
	refusal := (*auth.Refusal)(nil)
	switch {
	case errors.As(err, &refusal):
		message = refusal.Reason
	case remote && scope != "":
		message = fmt.Sprintf(
			"credentials not accepted for workspace %q: the API key or login was revoked or has expired, the workspace is paused, or this login has no access to it%s",
			scope, e.dashboardHint())
	case remote:
		message = "credentials not accepted: the API key or login was revoked or has expired, or its workspace is paused" + e.dashboardHint()
	case scope != "":
		message = fmt.Sprintf("invalid token, or scope %q not available to this login", scope)
	default:
		message = "invalid token"
	}
	return proto.CodeBadToken, message, tunnel.CloseAuth
}

// dashboardHint points at the web app this edge logs people in with, or is ""
// on an edge that has none.
func (e *Edge) dashboardHint() string {
	u, err := url.Parse(e.cfg.AuthDiscovery.VerificationURI)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return ". Check " + u.Scheme + "://" + u.Host + "/dashboard"
}

// workspaceName is how messages refer to a slug. Flat tokens have none and
// share one namespace.
func workspaceName(slug string) string {
	if slug == "" {
		return "this edge"
	}
	return fmt.Sprintf("workspace %q", slug)
}
