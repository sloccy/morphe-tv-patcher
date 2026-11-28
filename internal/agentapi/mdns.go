package agentapi

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"syscall"

	"golang.org/x/net/ipv4"
)

// ServiceType is what the TV app looks for on the LAN. Finding the server this way means nobody
// types an address with a remote; the app still has a field for one when mDNS is blocked.
const ServiceType = "_tvpatcher._tcp.local"

// soReusePort is SO_REUSEPORT on Linux, which the syscall package does not name.
const soReusePort = 0xf

const (
	typeA   = 1
	typePTR = 12
	typeTXT = 16
	typeSRV = 33
	typeAny = 255
	classIN = 1
	ttl     = 120
)

// Advertise answers mDNS questions for ServiceType until ctx ends, so the app on a TV can find this
// server without being told where it is. Each answer carries the address of the interface the
// question arrived on, which is the one that TV can reach. Best effort: without it the app is
// given the address by hand.
func Advertise(ctx context.Context, port int) error {
	// Share 5353 with whatever else answers mDNS on the host (avahi, for one): without this the bind
	// fails on most Linux machines.
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1) //nolint:gosec // a file descriptor
			if serr == nil {
				serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1) //nolint:gosec // a file descriptor
			}
		}); err != nil {
			return err
		}
		return serr
	}}
	pc, err := lc.ListenPacket(ctx, "udp4", "0.0.0.0:5353")
	if err != nil {
		return fmt.Errorf("mdns: %w", err)
	}
	p := ipv4.NewPacketConn(pc)
	if err := p.SetControlMessage(ipv4.FlagInterface, true); err != nil {
		_ = pc.Close()
		return fmt.Errorf("mdns: %w", err)
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	joined := 0
	ifaces, _ := net.Interfaces()
	for i := range ifaces {
		ifc := &ifaces[i]
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagMulticast == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if p.JoinGroup(ifc, group) == nil {
			joined++
		}
	}
	if joined == 0 {
		_ = pc.Close()
		return errors.New("mdns: no network interface could join the multicast group")
	}
	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()
	go serve(p, group, port)
	slog.Info("advertising on the LAN so TVs can find this server", "service", ServiceType, "port", port)
	return nil
}

func serve(p *ipv4.PacketConn, group *net.UDPAddr, port int) {
	buf := make([]byte, 1500)
	for {
		n, cm, src, err := p.ReadFrom(buf)
		if err != nil {
			return // closed
		}
		if cm == nil {
			continue
		}
		unicast, ok := asked(buf[:n])
		if !ok {
			continue
		}
		ifc, err := net.InterfaceByIndex(cm.IfIndex)
		if err != nil {
			continue
		}
		ip := firstIPv4(ifc)
		if ip == nil {
			continue
		}
		reply := response(ip, port)
		dst := net.Addr(group)
		if unicast {
			dst = src
		}
		_ = p.SetMulticastInterface(ifc)
		_, _ = p.WriteTo(reply, &ipv4.ControlMessage{IfIndex: cm.IfIndex}, dst)
	}
}

func firstIPv4(ifc *net.Interface) net.IP {
	addrs, _ := ifc.Addrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			return ipn.IP.To4()
		}
	}
	return nil
}

// asked reports whether a packet is a query for our service, and whether the asker wants the
// answer straight back to it (the top bit of the class, "QU").
func asked(b []byte) (unicast, ok bool) {
	if len(b) < 12 || b[2]&0x80 != 0 { // too short, or a response
		return false, false
	}
	qd := int(binary.BigEndian.Uint16(b[4:]))
	off := 12
	for range qd {
		name, next, err := readName(b, off)
		if err != nil || next+4 > len(b) {
			return false, false
		}
		qt := binary.BigEndian.Uint16(b[next:])
		qc := binary.BigEndian.Uint16(b[next+2:])
		off = next + 4
		if strings.EqualFold(name, ServiceType) && (qt == typePTR || qt == typeAny) && qc&0x7fff == classIN {
			return qc&0x8000 != 0, true
		}
	}
	return false, false
}

func readName(b []byte, off int) (name string, next int, err error) {
	var labels []string
	jumped := false
	for range 20 {
		if off >= len(b) {
			return "", 0, errors.New("short")
		}
		l := int(b[off])
		switch {
		case l == 0:
			if !jumped {
				next = off + 1
			}
			return strings.Join(labels, "."), next, nil
		case l&0xc0 == 0xc0:
			if off+1 >= len(b) {
				return "", 0, errors.New("short")
			}
			if !jumped {
				next = off + 2
			}
			jumped = true
			off = int(binary.BigEndian.Uint16(b[off:]) & 0x3fff)
		default:
			if off+1+l > len(b) {
				return "", 0, errors.New("short")
			}
			labels = append(labels, string(b[off+1:off+1+l]))
			off += 1 + l
		}
	}
	return "", 0, errors.New("loop")
}

func encodeName(name string) []byte {
	var out []byte
	for l := range strings.SplitSeq(name, ".") {
		out = append(out, byte(min(len(l), 63))) //nolint:gosec // a DNS label is at most 63 bytes
		out = append(out, l...)
	}
	return append(out, 0)
}

func record(name string, typ uint16, data []byte, flush bool) []byte {
	out := encodeName(name)
	class := uint16(classIN)
	if flush {
		class |= 0x8000
	}
	out = binary.BigEndian.AppendUint16(out, typ)
	out = binary.BigEndian.AppendUint16(out, class)
	out = binary.BigEndian.AppendUint32(out, ttl)
	out = binary.BigEndian.AppendUint16(out, uint16(min(len(data), 0xffff))) //nolint:gosec // a few dozen bytes
	return append(out, data...)
}

// response is the answer to a question for ServiceType: the pointer, where the service is, and the
// address of the host, so the asker needs no second question.
func response(ip net.IP, port int) []byte {
	const instance = "TV Patcher"
	host := "tv-patcher.local"
	full := instance + "." + ServiceType
	srv := binary.BigEndian.AppendUint16(nil, 0)
	srv = binary.BigEndian.AppendUint16(srv, 0)
	srv = binary.BigEndian.AppendUint16(srv, uint16(port)) //nolint:gosec // a port number
	srv = append(srv, encodeName(host)...)
	out := make([]byte, 0, 256)
	out = append(out, 0, 0, 0x84, 0, 0, 0, 0, 4, 0, 0, 0, 0) // response, authoritative; 4 answers
	out = append(out, record(ServiceType, typePTR, encodeName(full), false)...)
	out = append(out, record(full, typeSRV, srv, true)...)
	out = append(out, record(full, typeTXT, []byte{0}, true)...)
	out = append(out, record(host, typeA, ip.To4(), true)...)
	return out
}
