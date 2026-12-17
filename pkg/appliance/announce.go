package appliance

import (
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"
)

// RFC 4861 section 10 caps unsolicited neighbour advertisements at three, spaced by the one-second
// retransmission timer. IPv4 follows the same schedule.
const (
	announceRepeat = 3
	announceEvery  = time.Second
)

type Announcement struct {
	Interface string
	Index     int
	MAC       net.HardwareAddr
	IP        netip.Addr
}

func (n Announcement) key() string {
	return n.MAC.String() + "/" + n.IP.String() + "/" + n.Interface
}

type Announcer struct {
	Log     *slog.Logger
	List    func() ([]Announcement, error)
	Send    func(Announcement) error
	Changes <-chan struct{}

	wait func(context.Context, time.Duration) bool
	warn sync.Once
}

// An IPv6 address in duplicate address detection cannot send yet. The kernel reports it again once it can.
var errAddressNotReady = errors.New("the address cannot send yet")

func (a *Appliance) AnnounceAddresses(ctx context.Context) {
	if n := systemAnnouncer(ctx, a.Log); n != nil {
		n.Run(ctx)
	}
}

func (n *Announcer) Run(ctx context.Context) {
	announced := map[string]bool{}
	changes := n.Changes
	for {
		announced = n.announceNew(ctx, announced)
		select {
		case <-ctx.Done():
			return
		case _, ok := <-changes:
			if !ok {
				if ctx.Err() != nil {
					return
				}
				n.warnOnce("watching for added addresses stopped, so ones added later are not announced", nil)
				changes = nil
			}
		}
	}
}

func (n *Announcer) announceNew(ctx context.Context, announced map[string]bool) map[string]bool {
	all, err := n.List()
	if err != nil {
		n.warnOnce("listing the addresses to announce", err)
		return announced
	}
	now := make(map[string]bool, len(all))
	var fresh []Announcement
	for _, a := range all {
		if announced[a.key()] {
			now[a.key()] = true
		} else {
			fresh = append(fresh, a)
		}
	}
	for i := range announceRepeat {
		if i > 0 && !n.pause(ctx) {
			return now
		}
		fresh = n.sendEach(fresh)
		if i == 0 {
			for _, a := range fresh {
				now[a.key()] = true
			}
		}
	}
	return now
}

func (n *Announcer) sendEach(addrs []Announcement) []Announcement {
	var sent []Announcement
	for _, a := range addrs {
		if err := n.Send(a); err != nil {
			if !errors.Is(err, errAddressNotReady) {
				n.warnOnce("announcing "+a.IP.String()+" on "+a.Interface, err)
			}
			continue
		}
		sent = append(sent, a)
	}
	return sent
}

func (n *Announcer) pause(ctx context.Context) bool {
	if n.wait != nil {
		return n.wait(ctx, announceEvery)
	}
	t := time.NewTimer(announceEvery)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (n *Announcer) warnOnce(what string, err error) {
	n.warn.Do(func() {
		if n.Log == nil {
			return
		}
		if err == nil {
			n.Log.Warn(what)
			return
		}
		n.Log.Warn("the appliance could not announce its addresses to the network, so clients may time out until it sends something itself: "+what, "error", err)
	})
}

func announcementsOf(ifi *net.Interface, addrs []net.Addr) []Announcement {
	if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 || len(ifi.HardwareAddr) != ethernetLen {
		return nil
	}
	var out []Announcement
	for _, s := range sourceAddresses(addrs) {
		if ip, err := netip.ParseAddr(s); err == nil {
			out = append(out, Announcement{Interface: ifi.Name, Index: ifi.Index, MAC: ifi.HardwareAddr, IP: ip})
		}
	}
	return out
}

const (
	ethernetLen   = 6
	arpFrameLen   = 42
	etherTypeARP  = 0x0806
	etherTypeIPv4 = 0x0800
	icmpv6NA      = 136
	naLen         = 32
)

// gratuitousARP is the ARP announcement of RFC 5227 section 2.3.
func gratuitousARP(mac net.HardwareAddr, ip netip.Addr) []byte {
	f := make([]byte, arpFrameLen)
	for i := range 6 {
		f[i] = 0xff
	}
	copy(f[6:12], mac)
	binary.BigEndian.PutUint16(f[12:14], etherTypeARP)
	binary.BigEndian.PutUint16(f[14:16], 1)
	binary.BigEndian.PutUint16(f[16:18], etherTypeIPv4)
	f[18], f[19] = ethernetLen, 4
	binary.BigEndian.PutUint16(f[20:22], 1)
	copy(f[22:28], mac)
	a := ip.As4()
	copy(f[28:32], a[:])
	copy(f[38:42], a[:])
	return f
}

// The unsolicited neighbour advertisement of RFC 4861 section 7.2.6. The checksum is left zero, which the
// kernel fills in on a raw ICMPv6 socket.
func unsolicitedNA(mac net.HardwareAddr, ip netip.Addr) []byte {
	p := make([]byte, naLen)
	p[0] = icmpv6NA
	p[4] = 0x20
	a := ip.As16()
	copy(p[8:24], a[:])
	p[24], p[25] = 2, 1
	copy(p[26:32], mac)
	return p
}
