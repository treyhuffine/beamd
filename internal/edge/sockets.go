package edge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
)

// Sockets are listening sockets that systemd opened and keeps open across
// restarts. Visitors and clients who connect while beamd restarts then wait a
// moment instead of being refused. Either may be nil, and beamd opens that one
// itself.
type Sockets struct {
	TCP net.Listener
	UDP *net.UDPConn
}

// systemdFirstFD is where systemd starts numbering the sockets it passes on.
const systemdFirstFD = 3

// InheritedSockets returns the sockets systemd passed to this process, or none
// when beamd was started any other way. See sd_listen_fds(3).
func InheritedSockets() (Sockets, error) {
	pid, count := os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS")
	if pid != strconv.Itoa(os.Getpid()) {
		return Sockets{}, nil
	}
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		_ = os.Unsetenv(name)
	}
	n, err := strconv.Atoi(count)
	if err != nil || n < 0 {
		return Sockets{}, fmt.Errorf("LISTEN_FDS is %q, want a number", count)
	}
	var sockets Sockets
	for i := range n {
		if err := sockets.add(os.NewFile(uintptr(systemdFirstFD+i), "systemd socket "+strconv.Itoa(i))); err != nil {
			return Sockets{}, err
		}
	}
	return sockets, nil
}

func (s *Sockets) add(file *os.File) error {
	defer file.Close() // the listener keeps its own copy
	ln, tcpErr := net.FileListener(file)
	if tcpErr == nil {
		if ln.Addr().Network() != "tcp" || s.TCP != nil {
			_ = ln.Close()
			return errors.New("the systemd socket unit must have exactly one TCP socket (ListenStream=443)")
		}
		s.TCP = ln
		return nil
	}
	conn, err := net.FilePacketConn(file)
	if err != nil {
		return fmt.Errorf("%s: %w", file.Name(), errors.Join(tcpErr, err))
	}
	udp, ok := conn.(*net.UDPConn)
	if !ok || s.UDP != nil {
		_ = conn.Close()
		return errors.New("the systemd socket unit may have only one UDP socket (ListenDatagram=443)")
	}
	s.UDP = udp
	return nil
}

// UseSockets makes Serve use sockets that are already open. Call it before Serve.
func (e *Edge) UseSockets(sockets Sockets) { e.sockets = sockets }
