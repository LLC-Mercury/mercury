package filescan

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// ClamAV talks to a clamd daemon over its TCP protocol. Commands are sent in
// the null-terminated form ("zINSTREAM\0"), which clamd answers the same way.
type clam struct {
	addr    string
	timeout time.Duration
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
}

// chunk is how much of a file goes into one INSTREAM chunk.
const chunk = 64 << 10

func newClam(addr string, timeout time.Duration, dial func(ctx context.Context, network, addr string) (net.Conn, error)) *clam {
	addr = strings.TrimPrefix(strings.TrimSpace(addr), "tcp://")
	if addr == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return &clam{addr: addr, timeout: timeout, dial: dial}
}

func (c *clam) connect(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return c.dial(ctx, "tcp", c.addr)
}

// ping asks for the daemon's version, which also proves the protocol works.
func (c *clam) ping(ctx context.Context) (string, error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(c.timeout))
	if _, err := conn.Write([]byte("zVERSION\x00")); err != nil {
		return "", err
	}
	resp, err := readReply(conn)
	if err != nil {
		return "", err
	}
	if resp == "" {
		return "", errors.New("empty reply")
	}
	return resp, nil
}

// scan streams r to clamd. It returns the signature name when a virus was
// found, and an error when the daemon could not give an answer.
func (c *clam) scan(ctx context.Context, r io.Reader) (virus string, err error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	_ = conn.SetWriteDeadline(time.Now().Add(c.timeout))
	if _, err := conn.Write([]byte("zINSTREAM\x00")); err != nil {
		return "", err
	}
	buf := make([]byte, 4+chunk)
	var werr error
	for {
		n, rerr := io.ReadFull(r, buf[4:])
		if n > 0 {
			binary.BigEndian.PutUint32(buf[:4], uint32(n)) //nolint:gosec // a chunk is at most the buffer size
			_ = conn.SetWriteDeadline(time.Now().Add(c.timeout))
			if _, werr = conn.Write(buf[:4+n]); werr != nil {
				break // clamd may have answered already (size limit): read its reply below
			}
		}
		if rerr != nil {
			if rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
				return "", rerr
			}
			break
		}
	}
	if werr == nil {
		_ = conn.SetWriteDeadline(time.Now().Add(c.timeout))
		_, werr = conn.Write([]byte{0, 0, 0, 0})
	}
	_ = conn.SetReadDeadline(time.Now().Add(c.timeout))
	resp, rerr := readReply(conn)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if rerr != nil {
		if werr != nil {
			return "", werr
		}
		return "", rerr
	}
	return parseReply(resp)
}

func readReply(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, 4096))
	s := strings.Trim(string(b), "\x00\r\n ")
	if err != nil && s == "" {
		return "", err
	}
	return s, nil
}

// parseReply reads "stream: OK", "stream: Name FOUND" or "... ERROR".
func parseReply(resp string) (string, error) {
	switch {
	case strings.HasSuffix(resp, " OK"):
		return "", nil
	case strings.HasSuffix(resp, " FOUND"):
		name := strings.TrimSuffix(resp, " FOUND")
		if i := strings.Index(name, ": "); i >= 0 {
			name = name[i+2:]
		}
		if name == "" {
			name = "malware"
		}
		return name, nil
	case resp == "":
		return "", errors.New("no reply from clamd")
	default:
		return "", fmt.Errorf("clamd: %s", resp)
	}
}
