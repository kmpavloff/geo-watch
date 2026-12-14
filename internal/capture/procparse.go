package capture

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// TCP-состояния из /proc/net/tcp (hex в колонке st).
const (
	tcpEstablished = 0x01
	tcpSynRecv     = 0x03
	tcpTimeWait    = 0x06
	tcpCloseWait   = 0x08
	tcpListen      = 0x0A
)

var tcpStates = map[uint8]string{
	0x01: "ESTABLISHED", 0x02: "SYN_SENT", 0x03: "SYN_RECV", 0x04: "FIN_WAIT1",
	0x05: "FIN_WAIT2", 0x06: "TIME_WAIT", 0x07: "CLOSE", 0x08: "CLOSE_WAIT",
	0x09: "LAST_ACK", 0x0B: "CLOSING", 0x0C: "NEW_SYN_RECV",
}

// Sock — одна строка /proc/net/{tcp,tcp6}.
type Sock struct {
	Local, Remote netip.AddrPort
	State         uint8
	UID           int
	Inode         uint64
}

func (s Sock) StateName() string {
	if n, ok := tcpStates[s.State]; ok {
		return n
	}
	return fmt.Sprintf("0x%02X", s.State)
}

// parseProcNet читает /proc/net/tcp или tcp6.
func parseProcNet(path string) ([]Sock, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []Sock
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	sc.Scan() // заголовок
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		local, err1 := parseProcAddr(fields[1])
		remote, err2 := parseProcAddr(fields[2])
		st, err3 := strconv.ParseUint(fields[3], 16, 8)
		uid, err4 := strconv.Atoi(fields[7])
		ino, err5 := strconv.ParseUint(fields[9], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			continue
		}
		out = append(out, Sock{Local: local, Remote: remote, State: uint8(st), UID: uid, Inode: ino})
	}
	return out, sc.Err()
}

// parseProcAddr разбирает "0100007F:7774" или 32-символьный IPv6.
// Адреса в /proc лежат в little-endian по 32-битным словам.
func parseProcAddr(s string) (netip.AddrPort, error) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return netip.AddrPort{}, fmt.Errorf("bad address %q", s)
	}
	addrHex, portHex := s[:i], s[i+1:]
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return netip.AddrPort{}, err
	}
	raw, err := hex.DecodeString(addrHex)
	if err != nil {
		return netip.AddrPort{}, err
	}
	if len(raw) != 4 && len(raw) != 16 {
		return netip.AddrPort{}, fmt.Errorf("bad address length %d", len(raw))
	}
	for w := 0; w < len(raw); w += 4 { // каждое 32-битное слово переворачивается
		raw[w], raw[w+3] = raw[w+3], raw[w]
		raw[w+1], raw[w+2] = raw[w+2], raw[w+1]
	}
	if len(raw) == 4 {
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte(raw)), uint16(port)), nil
	}
	a, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(a.Unmap(), uint16(port)), nil
}
