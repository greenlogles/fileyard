package backup

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// From linux/inet_diag.h, linux/sock_diag.h and linux/tcp.h, which package
// syscall does not cover.
const (
	netlinkSockDiag  = 4
	sockDiagByFamily = 20
	diagInfo         = 2
	diagMsgLen       = 72
	diagInodeAt      = 68
	bytesAckedAt     = 120
	tcpEstablished   = 1
	tcpCloseWait     = 8
)

// sentBytes reports, for every TCP connection of a process, how many bytes the
// other side has acknowledged. The kernel is asked because restic is not able
// to say: its progress counts bytes read, most of which are never sent when
// little has changed.
func sentBytes(pid int) (map[uint32]uint64, error) {
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	fds, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	own := map[uint32]bool{}
	for _, fd := range fds {
		link, err := os.Readlink(dir + "/" + fd.Name())
		if err != nil {
			continue
		}
		if id, ok := strings.CutPrefix(link, "socket:["); ok {
			if n, err := strconv.ParseUint(strings.TrimSuffix(id, "]"), 10, 32); err == nil {
				own[uint32(n)] = true
			}
		}
	}
	out := map[uint32]uint64{}
	if len(own) == 0 {
		return out, nil
	}
	for _, family := range []byte{syscall.AF_INET, syscall.AF_INET6} {
		if err := eachConn(family, func(inode uint32, acked uint64) {
			if own[inode] {
				out[inode] = acked
			}
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func eachConn(family byte, fn func(inode uint32, acked uint64)) error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, netlinkSockDiag)
	if err != nil {
		return fmt.Errorf("open socket diagnostics: %w", err)
	}
	defer syscall.Close(fd)
	if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &syscall.Timeval{Sec: 2}); err != nil {
		return fmt.Errorf("open socket diagnostics: %w", err)
	}
	ne := binary.NativeEndian
	req := make([]byte, syscall.NLMSG_HDRLEN+56)
	ne.PutUint32(req[0:], uint32(len(req)))
	ne.PutUint16(req[4:], sockDiagByFamily)
	ne.PutUint16(req[6:], syscall.NLM_F_REQUEST|syscall.NLM_F_DUMP)
	body := req[syscall.NLMSG_HDRLEN:]
	body[0], body[1], body[2] = family, syscall.IPPROTO_TCP, 1<<(diagInfo-1)
	ne.PutUint32(body[4:], 1<<tcpEstablished|1<<tcpCloseWait)
	if err := syscall.Sendto(fd, req, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return fmt.Errorf("ask for connections: %w", err)
	}
	buf := make([]byte, 64<<10)
	for {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read connections: %w", err)
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return fmt.Errorf("read connections: %w", err)
		}
		for _, m := range msgs {
			switch m.Header.Type {
			case syscall.NLMSG_DONE:
				return nil
			case syscall.NLMSG_ERROR:
				return errors.New("the kernel refused to list connections")
			}
			if len(m.Data) < diagMsgLen {
				continue
			}
			inode := ne.Uint32(m.Data[diagInodeAt:])
			for a := m.Data[diagMsgLen:]; len(a) >= 4; {
				l := int(ne.Uint16(a))
				if l < 4 || l > len(a) {
					break
				}
				if ne.Uint16(a[2:]) == diagInfo && l >= 4+bytesAckedAt+8 {
					fn(inode, ne.Uint64(a[4+bytesAckedAt:]))
				}
				a = a[min((l+3)&^3, len(a)):]
			}
		}
	}
}
