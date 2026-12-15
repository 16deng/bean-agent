package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// loopbackAddress accepts a bare HTTP origin with an explicit nonzero port.
func loopbackAddress(origin string) (string, error) {
	bad := errors.New("pairing URL must be http://NUMERIC_LOOPBACK:PORT")
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || origin != "http://"+u.Host {
		return "", bad
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || port == "" || strings.Trim(port, "0123456789") != "" {
		return "", bad
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" || !ip.IsLoopback() {
		return "", bad
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || u.Host != net.JoinHostPort(host, port) {
		return "", bad
	}
	return net.JoinHostPort(ip.String(), strconv.FormatUint(n, 10)), nil
}

func DecodePairing(raw []byte) (p domain.PairCode, err error) {
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{"code": &p.Code, "device": &p.Device, "generation": &p.Generation}) || !validPairing(p) {
		return domain.PairCode{}, domain.Invalid
	}
	return p, nil
}

// DecodeDeviceSession validates a Device identity from pairing or saved state.
func DecodeDeviceSession(raw []byte) (domain.DeviceSession, error) {
	var s domain.DeviceSession
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{"ticket": &s.Ticket, "thread_id": &s.Thread, "device": &s.Device, "generation": &s.Generation}) ||
		s.Thread != domain.Thread || !domain.ValidRequestKey(s.Device) || !domain.ValidDigest(s.Generation) || !domain.ValidDigest(s.Ticket) ||
		s.Ticket == s.Device || s.Ticket == s.Generation || s.Generation == s.Device {
		return domain.DeviceSession{}, domain.Invalid
	}
	return s, nil
}

func validPairing(p domain.PairCode) bool {
	return domain.ValidDigest(p.Code) && domain.ValidRequestKey(p.Device) && domain.ValidDigest(p.Generation) &&
		p.Code != p.Device && p.Generation != p.Code && p.Generation != p.Device
}

// PairDevice and RevokeDevice use the existing owner Bearer credential but
// never return arbitrary error bodies from the peer.
func (c Client) PairDevice(ctx context.Context, device string, ttl int) (domain.PairCode, error) {
	if !domain.ValidRequestKey(device) || ttl < 0 || ttl > 300 {
		return domain.PairCode{}, domain.Invalid
	}
	raw, err := c.deviceRequest(ctx, "POST", "/v1/pairings", "Bearer "+c.Token, struct {
		Device string `json:"device"`
		TTL    int    `json:"ttl_seconds,omitempty"`
	}{device, ttl}, 201)
	if err != nil {
		return domain.PairCode{}, err
	}
	p, err := DecodePairing(raw)
	if err != nil || p.Device != device {
		return domain.PairCode{}, invalidReply
	}
	return p, nil
}

func (c Client) RevokeDevice(ctx context.Context, device, generation string) error {
	if !domain.ValidRequestKey(device) || !domain.ValidDigest(generation) {
		return domain.Invalid
	}
	raw, err := c.deviceRequest(ctx, "POST", "/v1/devices/"+device+"/revoke", "Bearer "+c.Token, map[string]string{"generation": generation}, 200)
	if err != nil {
		return err
	}
	var revoked bool
	if !exactFields(raw, map[string]any{"revoked": &revoked}) || !revoked {
		return invalidReply
	}
	return nil
}

// DeviceClient is bound to a numeric loopback origin. It never reads a token
// from the environment or uses the Bearer authentication scheme.
type DeviceClient struct{ addr, ticket string }

func NewDeviceClient(origin, ticket string) (DeviceClient, error) {
	addr, err := loopbackAddress(origin)
	if err != nil {
		return DeviceClient{}, err
	}
	if !domain.ValidDigest(ticket) {
		return DeviceClient{}, domain.InvalidDeviceTicket
	}
	return DeviceClient{addr, ticket}, nil
}

// NewPairing binds and validates the destination before any local state is made.
func NewPairing(origin string) (Pairing, error) {
	addr, err := loopbackAddress(origin)
	return Pairing{addr}, err
}

type Pairing struct{ addr string }

func (p Pairing) Redeem(ctx context.Context, envelope domain.PairCode) (s domain.DeviceSession, err error) {
	if p.addr == "" || !validPairing(envelope) {
		return s, domain.Invalid
	}
	c := Client{Addr: p.addr}
	raw, err := c.deviceRequest(ctx, "POST", "/v1/pairings/redeem", "", map[string]string{"code": envelope.Code}, 201)
	if err != nil {
		return s, err
	}
	s, err = DecodeDeviceSession(raw)
	if err != nil || s.Device != envelope.Device || s.Generation != envelope.Generation || s.Ticket == envelope.Code {
		return domain.DeviceSession{}, invalidReply
	}
	return s, nil
}

func (d DeviceClient) Claim(ctx context.Context, run int) (json.RawMessage, error) {
	if run < 1 {
		return nil, domain.Invalid
	}
	return d.call(ctx, "POST", fmt.Sprintf("/v1/runs/%d/claim", run), nil, 200)
}

// Start confirms that the exact claimed attempt entered the running state.
func (d DeviceClient) Start(ctx context.Context, run int, attempt, expectedInputSHA string) (domain.Delivery, error) {
	if run < 1 || run > 2147483647 || !domain.ValidRequestKey(attempt) || !domain.ValidDigest(expectedInputSHA) {
		return domain.Delivery{}, domain.Invalid
	}
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/start", run, attempt)
	raw, err := d.call(ctx, "POST", path, map[string]string{"sha256": expectedInputSHA}, 200)
	if err != nil {
		return domain.Delivery{}, err
	}
	delivery, ok := attemptState(raw, run, attempt, expectedInputSHA, "running")
	if !ok {
		return domain.Delivery{}, invalidReply
	}
	return delivery, nil
}

func (d DeviceClient) Report(ctx context.Context, run int, attempt, hash string, code []byte) (domain.ResultReceipt, error) {
	return report(ctx, d.call, run, attempt, hash, code)
}

func (d DeviceClient) call(ctx context.Context, method, path string, body any, status int) (json.RawMessage, error) {
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return nil, domain.InvalidDeviceTicket
	}
	return (Client{Addr: d.addr}).deviceRequest(ctx, method, path, "Device "+d.ticket, body, status)
}

func (c Client) deviceRequest(ctx context.Context, method, path, auth string, body any, status int) (json.RawMessage, error) {
	raw, err := c.request(ctx, method, path, body, status, auth, false, nil)
	if e, ok := err.(replyStatus); ok {
		switch int(e) {
		case 400:
			return nil, domain.Invalid
		case 401:
			switch {
			case path == "/v1/pairings/redeem":
				return nil, domain.InvalidPairing
			case strings.HasPrefix(auth, "Device "):
				return nil, domain.InvalidDeviceTicket
			default:
				return nil, errors.New("unauthenticated")
			}
		case 403:
			return nil, domain.Denied
		case 404:
			return nil, domain.Missing
		case 409:
			if path == "/v1/pairings" {
				return nil, domain.AlreadyPaired
			}
		case 501:
			return nil, domain.Unavailable
		}
		return nil, fmt.Errorf("BeanAgent returned HTTP %d", int(e))
	}
	if err != nil {
		// Do not expose request construction, encoding, or transport details.
		if errors.Is(err, ErrNoReply) {
			return nil, ErrNoReply
		}
		return nil, invalidReply
	}
	return raw, nil
}
