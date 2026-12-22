package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"syscall"
	"time"
)

// addDelay is `tc qdisc replace dev <name> root netem delay <d>`, for a machine
// that has no tc.
func addDelay(name string, d time.Duration) error {
	dev, err := net.InterfaceByName(name)
	if err != nil {
		return err
	}
	attr := func(kind uint16, value []byte) []byte {
		b := binary.LittleEndian.AppendUint16(nil, uint16(4+len(value)))
		b = append(binary.LittleEndian.AppendUint16(b, kind), value...)
		return append(b, make([]byte, (4-len(b)%4)%4)...)
	}
	const (
		tcaKind, tcaOptions = 1, 2
		tcRoot              = 0xFFFFFFFF
		nanosecondsPerTick  = 64
		queuePackets        = 200_000
	)
	var msg bytes.Buffer
	for _, v := range []uint32{0, uint32(dev.Index), 0, tcRoot, 0} { // struct tcmsg
		_ = binary.Write(&msg, binary.LittleEndian, v)
	}
	msg.Write(attr(tcaKind, []byte("netem\x00")))
	var options bytes.Buffer // struct tc_netem_qopt
	for _, v := range []uint32{uint32(d.Nanoseconds() / nanosecondsPerTick), queuePackets, 0, 0, 0, 0} {
		_ = binary.Write(&options, binary.LittleEndian, v)
	}
	msg.Write(attr(tcaOptions, options.Bytes()))

	var packet bytes.Buffer
	_ = binary.Write(&packet, binary.LittleEndian, syscall.NlMsghdr{
		Len:   uint32(syscall.NLMSG_HDRLEN + msg.Len()),
		Type:  syscall.RTM_NEWQDISC,
		Flags: syscall.NLM_F_REQUEST | syscall.NLM_F_ACK | syscall.NLM_F_CREATE | syscall.NLM_F_REPLACE,
	})
	packet.Write(msg.Bytes())

	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, syscall.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := syscall.Sendto(fd, packet.Bytes(), 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	reply := make([]byte, 4096)
	n, _, err := syscall.Recvfrom(fd, reply, 0)
	if err != nil {
		return err
	}
	if n >= 20 {
		if code := int32(binary.LittleEndian.Uint32(reply[16:20])); code != 0 {
			return syscall.Errno(-code)
		}
	}
	return nil
}
