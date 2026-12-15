package iot

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// CoAP message types (RFC 7252 Section 3).
const (
	CoAPCON byte = 0
	CoAPNON byte = 1
	CoAPACK byte = 2
	CoAPRST byte = 3
)

// CoAPCode represents an 8-bit CoAP method or response code (class.detail).
type CoAPCode byte

// CoAP method and response codes (RFC 7252 Section 12.1).
const (
	CoAPEmpty               CoAPCode = 0
	CoAPGET                 CoAPCode = 1   // 0.01
	CoAPPOST                CoAPCode = 2   // 0.02
	CoAPPUT                 CoAPCode = 3   // 0.03
	CoAPDELETE              CoAPCode = 4   // 0.04
	CoAPCreated             CoAPCode = 65  // 2.01
	CoAPDeleted             CoAPCode = 66  // 2.02
	CoAPValid               CoAPCode = 67  // 2.03
	CoAPChanged             CoAPCode = 68  // 2.04
	CoAPContent             CoAPCode = 69  // 2.05
	CoAPBadRequest          CoAPCode = 128 // 4.00
	CoAPNotFound            CoAPCode = 132 // 4.04
	CoAPMethodNotAllowed    CoAPCode = 133 // 4.05
	CoAPInternalServerError CoAPCode = 160 // 5.00
)

// String returns the standard class.detail representation (e.g. "2.05").
func (c CoAPCode) String() string {
	return fmt.Sprintf("%d.%02d", c>>5, c&0x1f)
}

// CoAP option numbers (RFC 7252 Section 12.2 & RFC 7641).
const (
	CoAPOptObserve       uint16 = 6
	CoAPOptUriPath       uint16 = 11
	CoAPOptContentFormat uint16 = 12
	CoAPOptUriQuery      uint16 = 15
)

// CoAP content formats (RFC 7252 Section 12.3).
const (
	CoAPFormatTextPlain uint16 = 0
	CoAPFormatJSON      uint16 = 50
	CoAPFormatCBOR      uint16 = 60
)

var (
	// ErrCoAPInvalid indicates a malformed CoAP packet.
	ErrCoAPInvalid = errors.New("iot/coap: invalid packet")
	// ErrCoAPClosed indicates the CoAP server is closed.
	ErrCoAPClosed = errors.New("iot/coap: server closed")
)

// CoAPOption represents a single CoAP option.
type CoAPOption struct {
	Number uint16
	Value  []byte
}

// CoAPPacket represents an RFC 7252 CoAP message.
type CoAPPacket struct {
	Type      byte
	Code      CoAPCode
	MessageID uint16
	Token     []byte
	Options   []CoAPOption
	Payload   []byte
}

// URIPath reconstructs the '/' prefixed URI path from Uri-Path options.
func (p CoAPPacket) URIPath() string {
	var segs []string
	for _, opt := range p.Options {
		if opt.Number == CoAPOptUriPath {
			segs = append(segs, string(opt.Value))
		}
	}
	if len(segs) == 0 {
		return "/"
	}
	return "/" + strings.Join(segs, "/")
}

// QueryParams parses Uri-Query options into a key-value map.
func (p CoAPPacket) QueryParams() map[string]string {
	out := make(map[string]string)
	for _, opt := range p.Options {
		if opt.Number == CoAPOptUriQuery {
			s := string(opt.Value)
			if k, v, ok := strings.Cut(s, "="); ok {
				out[k] = v
			} else {
				out[s] = ""
			}
		}
	}
	return out
}

// ObserveOption returns the uint32 Observe option value if present.
func (p CoAPPacket) ObserveOption() (uint32, bool) {
	for _, opt := range p.Options {
		if opt.Number == CoAPOptObserve {
			var v uint32
			for _, b := range opt.Value {
				v = (v << 8) | uint32(b)
			}
			return v, true
		}
	}
	return 0, false
}

// MarshalCoAP encodes a CoAPPacket into RFC 7252 wire bytes.
func MarshalCoAP(p CoAPPacket) ([]byte, error) {
	if len(p.Token) > 8 {
		return nil, fmt.Errorf("%w: token length %d > 8", ErrCoAPInvalid, len(p.Token))
	}
	buf := make([]byte, 4+len(p.Token))
	buf[0] = (1 << 6) | ((p.Type & 0x03) << 4) | byte(len(p.Token)&0x0f)
	buf[1] = byte(p.Code)
	binary.BigEndian.PutUint16(buf[2:4], p.MessageID)
	copy(buf[4:], p.Token)

	if len(p.Options) > 0 {
		opts := make([]CoAPOption, len(p.Options))
		copy(opts, p.Options)
		sort.SliceStable(opts, func(i, j int) bool {
			return opts[i].Number < opts[j].Number
		})
		var prev uint16
		for _, opt := range opts {
			delta := opt.Number - prev
			prev = opt.Number
			length := len(opt.Value)

			dNib, dExt := encodeCoAPExt(int(delta))
			lNib, lExt := encodeCoAPExt(length)
			buf = append(buf, (dNib<<4)|lNib)
			buf = append(buf, dExt...)
			buf = append(buf, lExt...)
			buf = append(buf, opt.Value...)
		}
	}

	if len(p.Payload) > 0 {
		buf = append(buf, 0xFF)
		buf = append(buf, p.Payload...)
	}
	return buf, nil
}

func encodeCoAPExt(v int) (byte, []byte) {
	switch {
	case v < 13:
		return byte(v), nil
	case v < 269:
		return 13, []byte{byte(v - 13)}
	default:
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(v-269))
		return 14, ext[:]
	}
}

// UnmarshalCoAP decodes RFC 7252 wire bytes into a CoAPPacket.
func UnmarshalCoAP(data []byte) (CoAPPacket, error) {
	if len(data) < 4 {
		return CoAPPacket{}, ErrCoAPInvalid
	}
	ver := data[0] >> 6
	if ver != 1 {
		return CoAPPacket{}, fmt.Errorf("%w: unsupported version %d", ErrCoAPInvalid, ver)
	}
	t := (data[0] >> 4) & 0x03
	tkl := int(data[0] & 0x0f)
	if tkl > 8 || len(data) < 4+tkl {
		return CoAPPacket{}, ErrCoAPInvalid
	}

	pkt := CoAPPacket{
		Type:      t,
		Code:      CoAPCode(data[1]),
		MessageID: binary.BigEndian.Uint16(data[2:4]),
	}
	if tkl > 0 {
		pkt.Token = make([]byte, tkl)
		copy(pkt.Token, data[4:4+tkl])
	}

	rest := data[4+tkl:]
	var optNum uint16
	for len(rest) > 0 {
		if rest[0] == 0xFF {
			rest = rest[1:]
			if len(rest) == 0 {
				return CoAPPacket{}, fmt.Errorf("%w: empty payload after 0xFF marker", ErrCoAPInvalid)
			}
			pkt.Payload = make([]byte, len(rest))
			copy(pkt.Payload, rest)
			break
		}
		dNib := rest[0] >> 4
		lNib := rest[0] & 0x0f
		rest = rest[1:]

		delta, next, err := decodeCoAPExt(dNib, rest)
		if err != nil {
			return CoAPPacket{}, err
		}
		rest = next

		length, next, err := decodeCoAPExt(lNib, rest)
		if err != nil {
			return CoAPPacket{}, err
		}
		rest = next

		if len(rest) < length {
			return CoAPPacket{}, ErrCoAPInvalid
		}
		optNum += uint16(delta)
		val := make([]byte, length)
		copy(val, rest[:length])
		pkt.Options = append(pkt.Options, CoAPOption{Number: optNum, Value: val})
		rest = rest[length:]
	}

	return pkt, nil
}

func decodeCoAPExt(nib byte, data []byte) (int, []byte, error) {
	switch {
	case nib < 13:
		return int(nib), data, nil
	case nib == 13:
		if len(data) < 1 {
			return 0, nil, ErrCoAPInvalid
		}
		return int(data[0]) + 13, data[1:], nil
	case nib == 14:
		if len(data) < 2 {
			return 0, nil, ErrCoAPInvalid
		}
		return int(binary.BigEndian.Uint16(data[:2])) + 269, data[2:], nil
	default:
		return 0, nil, ErrCoAPInvalid
	}
}

// --- CoAP Server & Router ---

// CoAPHandler handles a CoAP request.
type CoAPHandler func(c *CoAPContext)

// CoAPContext provides request data and response helpers to a CoAPHandler.
type CoAPContext struct {
	server  *CoAPServer
	pc      net.PacketConn
	addr    net.Addr
	pkt     CoAPPacket
	path    string
	params  map[string]string
	queries map[string]string
	replied bool
}

// Packet returns the decoded incoming CoAP packet.
func (c *CoAPContext) Packet() CoAPPacket { return c.pkt }

// Path returns the request URI path.
func (c *CoAPContext) Path() string { return c.path }

// Payload returns the request payload bytes.
func (c *CoAPContext) Payload() []byte { return c.pkt.Payload }

// RemoteAddr returns the client UDP address.
func (c *CoAPContext) RemoteAddr() net.Addr { return c.addr }

// Param returns a path parameter extracted from a `:param` route segment.
func (c *CoAPContext) Param(key string) string { return c.params[key] }

// Query returns a Uri-Query parameter value.
func (c *CoAPContext) Query(key string) string { return c.queries[key] }

// Reply sends a CoAP response (ACK for CON requests, NON for NON requests)
// with the given code, payload, and optional Content-Format.
func (c *CoAPContext) Reply(code CoAPCode, payload []byte, contentFormat ...uint16) error {
	c.replied = true
	respType := CoAPNON
	if c.pkt.Type == CoAPCON {
		respType = CoAPACK
	}
	resp := CoAPPacket{
		Type:      respType,
		Code:      code,
		MessageID: c.pkt.MessageID,
		Token:     c.pkt.Token,
		Payload:   payload,
	}
	if c.pkt.Code == CoAPGET {
		if obs, ok := c.pkt.ObserveOption(); ok && obs == 0 && code == CoAPContent {
			seq := c.server.registerObserver(c.path, c.addr, c.pkt.Token)
			resp.Options = append(resp.Options, CoAPOption{
				Number: CoAPOptObserve,
				Value:  encodeCoAPUint(seq),
			})
		}
	}
	if len(contentFormat) > 0 {
		resp.Options = append(resp.Options, CoAPOption{
			Number: CoAPOptContentFormat,
			Value:  encodeCoAPUint(contentFormat[0]),
		})
	}
	raw, err := MarshalCoAP(resp)
	if err != nil {
		return err
	}
	_, err = c.pc.WriteTo(raw, c.addr)
	return err
}

func encodeCoAPUint[T ~uint16 | ~uint32](v T) []byte {
	n := uint32(v)
	switch {
	case n == 0:
		return nil
	case n <= 0xFF:
		return []byte{byte(n)}
	case n <= 0xFFFF:
		return []byte{byte(n >> 8), byte(n)}
	default:
		return []byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
	}
}

type coapRoute struct {
	code     CoAPCode
	segments []string
	handler  CoAPHandler
}

type coapObserver struct {
	addr  net.Addr
	token []byte
	seq   uint32
}

// CoAPServer is a pure Go RFC 7252 CoAP over UDP server with `:param` routing
// and RFC 7641 Observe notifications.
type CoAPServer struct {
	mu        sync.RWMutex
	routes    []coapRoute
	observers map[string][]*coapObserver
	conns     []net.PacketConn
	closed    bool
	nextMsgID atomic.Uint32
}

// NewCoAP creates a new CoAPServer.
func NewCoAP() *CoAPServer {
	return &CoAPServer{
		observers: make(map[string][]*coapObserver),
	}
}

// Get registers a CoAP GET handler for path (supports `:param` segments).
func (s *CoAPServer) Get(path string, h CoAPHandler) { s.addRoute(CoAPGET, path, h) }

// Post registers a CoAP POST handler for path (supports `:param` segments).
func (s *CoAPServer) Post(path string, h CoAPHandler) { s.addRoute(CoAPPOST, path, h) }

// Put registers a CoAP PUT handler for path (supports `:param` segments).
func (s *CoAPServer) Put(path string, h CoAPHandler) { s.addRoute(CoAPPUT, path, h) }

// Delete registers a CoAP DELETE handler for path (supports `:param` segments).
func (s *CoAPServer) Delete(path string, h CoAPHandler) { s.addRoute(CoAPDELETE, path, h) }

func (s *CoAPServer) addRoute(code CoAPCode, path string, h CoAPHandler) {
	segs := splitCoAPPath(path)
	s.mu.Lock()
	s.routes = append(s.routes, coapRoute{code: code, segments: segs, handler: h})
	s.mu.Unlock()
}

func splitCoAPPath(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func (s *CoAPServer) matchRoute(code CoAPCode, path string) (CoAPHandler, map[string]string) {
	segs := splitCoAPPath(path)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.routes {
		if r.code != code || len(r.segments) != len(segs) {
			continue
		}
		var params map[string]string
		matched := true
		for i, rs := range r.segments {
			if strings.HasPrefix(rs, ":") {
				if params == nil {
					params = make(map[string]string)
				}
				params[rs[1:]] = segs[i]
			} else if rs != segs[i] {
				matched = false
				break
			}
		}
		if matched {
			return r.handler, params
		}
	}
	return nil, nil
}

func (s *CoAPServer) registerObserver(path string, addr net.Addr, token []byte) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	obsList := s.observers[path]
	for _, o := range obsList {
		if o.addr.String() == addr.String() && string(o.token) == string(token) {
			o.seq++
			return o.seq
		}
	}
	o := &coapObserver{
		addr:  addr,
		token: append([]byte(nil), token...),
		seq:   1,
	}
	s.observers[path] = append(obsList, o)
	return o.seq
}

// Notify sends a CoAP Observe notification (2.05 Content) to all subscribers
// observing path.
func (s *CoAPServer) Notify(path string, payload []byte) {
	s.mu.Lock()
	obsList := make([]*coapObserver, len(s.observers[path]))
	copy(obsList, s.observers[path])
	var pc net.PacketConn
	if len(s.conns) > 0 {
		pc = s.conns[0]
	}
	type notif struct {
		addr  net.Addr
		token []byte
		seq   uint32
	}
	notifs := make([]notif, 0, len(obsList))
	for _, o := range obsList {
		o.seq++
		notifs = append(notifs, notif{
			addr:  o.addr,
			token: o.token,
			seq:   o.seq,
		})
	}
	s.mu.Unlock()

	if pc == nil {
		return
	}
	for _, n := range notifs {
		pkt := CoAPPacket{
			Type:      CoAPNON,
			Code:      CoAPContent,
			MessageID: uint16(s.nextMsgID.Add(1)),
			Token:     n.token,
			Options: []CoAPOption{
				{Number: CoAPOptObserve, Value: encodeCoAPUint(n.seq)},
			},
			Payload: payload,
		}
		if raw, err := MarshalCoAP(pkt); err == nil {
			_, _ = pc.WriteTo(raw, n.addr)
		}
	}
}

// Listen binds a UDP socket on addr and serves CoAP requests.
func (s *CoAPServer) Listen(addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	return s.ServePacketConn(pc)
}

// ServePacketConn serves CoAP requests on pc until Close is called.
func (s *CoAPServer) ServePacketConn(pc net.PacketConn) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = pc.Close()
		return ErrCoAPClosed
	}
	s.conns = append(s.conns, pc)
	s.mu.Unlock()

	buf := make([]byte, 65535)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			s.mu.RLock()
			closed := s.closed
			s.mu.RUnlock()
			if closed {
				return nil
			}
			return err
		}
		raw := make([]byte, n)
		copy(raw, buf[:n])
		go s.handlePacket(pc, addr, raw)
	}
}

func (s *CoAPServer) handlePacket(pc net.PacketConn, addr net.Addr, raw []byte) {
	pkt, err := UnmarshalCoAP(raw)
	if err != nil {
		return
	}
	if pkt.Type == CoAPACK || pkt.Type == CoAPRST {
		return
	}
	path := pkt.URIPath()
	h, params := s.matchRoute(pkt.Code, path)
	ctx := &CoAPContext{
		server:  s,
		pc:      pc,
		addr:    addr,
		pkt:     pkt,
		path:    path,
		params:  params,
		queries: pkt.QueryParams(),
	}
	if h == nil {
		_ = ctx.Reply(CoAPNotFound, nil)
		return
	}
	h(ctx)
	if !ctx.replied && pkt.Type == CoAPCON {
		_ = ctx.Reply(CoAPContent, nil)
	}
}

// Close shuts down all PacketConns owned by the CoAPServer.
func (s *CoAPServer) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()

	var firstErr error
	for _, pc := range conns {
		if err := pc.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
