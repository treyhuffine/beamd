package edge

import (
	"net"
	"os"
	"strconv"
	"testing"
)

func TestSocketsFromSystemd(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	tcpFile := func() *os.File { f, _ := ln.(*net.TCPListener).File(); return f }
	udpFile := func() *os.File { f, _ := udp.File(); return f }

	var s Sockets
	for _, f := range []*os.File{tcpFile(), udpFile()} {
		if err := s.add(f); err != nil {
			t.Fatal(err)
		}
	}
	defer s.UDP.Close()
	if s.TCP.Addr().String() != ln.Addr().String() || s.UDP.LocalAddr().String() != udp.LocalAddr().String() {
		t.Errorf("got %s and %s", s.TCP.Addr(), s.UDP.LocalAddr())
	}
	// Closing ours leaves systemd's open, so connections keep queueing.
	_ = s.TCP.Close()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Errorf("the socket stopped listening along with one server process: %v", err)
	} else {
		_ = conn.Close()
	}

	if err := s.add(tcpFile()); err == nil {
		t.Error("a second TCP socket should be refused")
	}
	if err := s.add(udpFile()); err == nil {
		t.Error("a second UDP socket should be refused")
	}
}

func TestInheritedSocketsIgnoresAnotherProcess(t *testing.T) {
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()+1))
	t.Setenv("LISTEN_FDS", "2")
	if s, err := InheritedSockets(); err != nil || s.TCP != nil || s.UDP != nil {
		t.Errorf("took sockets meant for another process: %+v, %v", s, err)
	}
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("LISTEN_FDS", "many")
	if _, err := InheritedSockets(); err == nil {
		t.Error("a broken LISTEN_FDS should stop the server, not be ignored")
	}
	if os.Getenv("LISTEN_PID") != "" {
		t.Error("the variables should be gone after they're read")
	}
}
