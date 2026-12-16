package iot

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	kilat "github.com/Haslab-dev/KilatGo"
)

// MQTT v3.1.1 packet types (Section 2.2.1).
const (
	mqttCONNECT     byte = 1
	mqttCONNACK     byte = 2
	mqttPUBLISH     byte = 3
	mqttPUBACK      byte = 4
	mqttSUBSCRIBE   byte = 8
	mqttSUBACK      byte = 9
	mqttUNSUBSCRIBE byte = 10
	mqttUNSUBACK    byte = 11
	mqttPINGREQ     byte = 12
	mqttPINGRESP    byte = 13
	mqttDISCONNECT  byte = 14
)

// MQTT v3.1.1 CONNACK return codes (Section 3.2.2.3).
const (
	ConnAccepted          byte = 0
	ConnRefusedProtocol   byte = 1
	ConnRefusedIdentifier byte = 2
	ConnRefusedServer     byte = 3
	ConnRefusedBadAuth    byte = 4
	ConnRefusedNotAuth    byte = 5
)

var (
	// ErrMQTTProtocol indicates a malformed MQTT v3.1.1 packet.
	ErrMQTTProtocol = errors.New("iot/mqtt: protocol error")
	// ErrMQTTAuth indicates the broker rejected the client's credentials.
	ErrMQTTAuth = errors.New("iot/mqtt: connection refused (not authorized)")
	// ErrMQTTClosed indicates the broker or client connection is closed.
	ErrMQTTClosed = errors.New("iot/mqtt: connection closed")
)

// Message represents a published MQTT message.
type Message struct {
	Topic    string
	Payload  []byte
	QoS      byte
	Retain   bool
	Dup      bool
	ClientID string
}

// MessageHandler processes incoming MQTT messages.
type MessageHandler func(msg Message)

// MatchTopic reports whether topic matches an MQTT v3.1.1 topic filter
// supporting single-level ('+') and multi-level ('#') wildcards.
// Per MQTT 3.1.1 Section 4.7.2, filters starting with '+' or '#' do not
// match topics starting with '$'.
func MatchTopic(filter, topic string) bool {
	if filter == "" || topic == "" {
		return false
	}
	if strings.HasPrefix(topic, "$") && (strings.HasPrefix(filter, "+") || strings.HasPrefix(filter, "#")) {
		return false
	}
	filterLevels := strings.Split(filter, "/")
	topicLevels := strings.Split(topic, "/")

	for i, fl := range filterLevels {
		if fl == "#" {
			return i == len(filterLevels)-1
		}
		if i >= len(topicLevels) {
			return false
		}
		if fl != "+" && fl != topicLevels[i] {
			return false
		}
	}
	return len(topicLevels) == len(filterLevels)
}

// --- Wire Codec ---

func readMQTTPacket(r io.Reader) (pktType byte, flags byte, body []byte, err error) {
	var hdr [1]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, nil, err
	}
	pktType = hdr[0] >> 4
	flags = hdr[0] & 0x0f

	remLen, err := readMQTTRemainingLength(r)
	if err != nil {
		return 0, 0, nil, err
	}
	if remLen > 0 {
		body = make([]byte, remLen)
		if _, err = io.ReadFull(r, body); err != nil {
			return 0, 0, nil, err
		}
	}
	return pktType, flags, body, nil
}

func writeMQTTPacket(w io.Writer, pktType byte, flags byte, body []byte) error {
	var hdr [5]byte
	hdr[0] = (pktType << 4) | (flags & 0x0f)
	n := encodeMQTTRemainingLength(hdr[1:], len(body))
	if _, err := w.Write(hdr[:1+n]); err != nil {
		return err
	}
	if len(body) > 0 {
		_, err := w.Write(body)
		return err
	}
	return nil
}

func readMQTTRemainingLength(r io.Reader) (int, error) {
	multiplier := 1
	value := 0
	var b [1]byte
	for i := 0; i < 4; i++ {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		value += int(b[0]&0x7f) * multiplier
		if b[0]&0x80 == 0 {
			return value, nil
		}
		multiplier *= 128
	}
	return 0, fmt.Errorf("%w: malformed remaining length", ErrMQTTProtocol)
}

func encodeMQTTRemainingLength(dst []byte, length int) int {
	i := 0
	for {
		encoded := byte(length % 128)
		length /= 128
		if length > 0 {
			encoded |= 0x80
		}
		dst[i] = encoded
		i++
		if length == 0 {
			break
		}
	}
	return i
}

func appendMQTTBytes(buf []byte, b []byte) []byte {
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(b)))
	return append(buf, b...)
}

func appendMQTTString(buf []byte, s string) []byte {
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(s)))
	return append(buf, s...)
}

func readMQTTBytes(b []byte) ([]byte, []byte, error) {
	if len(b) < 2 {
		return nil, nil, ErrMQTTProtocol
	}
	n := int(binary.BigEndian.Uint16(b[:2]))
	if len(b) < 2+n {
		return nil, nil, ErrMQTTProtocol
	}
	out := make([]byte, n)
	copy(out, b[2:2+n])
	return out, b[2+n:], nil
}

func readMQTTString(b []byte) (string, []byte, error) {
	if len(b) < 2 {
		return "", nil, ErrMQTTProtocol
	}
	n := int(binary.BigEndian.Uint16(b[:2]))
	if len(b) < 2+n {
		return "", nil, ErrMQTTProtocol
	}
	return string(b[2 : 2+n]), b[2+n:], nil
}

// --- Broker ---

// BrokerOption configures a Broker.
type BrokerOption func(*Broker)

// WithAuth sets an authentication callback for incoming CONNECT packets.
func WithAuth(fn func(clientID, user, pass string) bool) BrokerOption {
	return func(b *Broker) {
		b.authFn = fn
	}
}

type brokerRoute struct {
	filter  string
	handler MessageHandler
}

type brokerInProcSub struct {
	id      uint64
	filter  string
	handler MessageHandler
}

type brokerSub struct {
	filter string
	qos    byte
}

type brokerClient struct {
	broker    *Broker
	conn      net.Conn
	clientID  string
	writeMu   sync.Mutex
	subsMu    sync.RWMutex
	subs      []brokerSub
	willTopic string
	willMsg   []byte
	willQoS   byte
	willRet   bool
	cleanDisc atomic.Bool
}

// Broker is an embeddable, zero-dependency MQTT v3.1.1 broker with
// server-side routing, retained messages, LWT, QoS 0/1, and HTTP SSE bridging.
type Broker struct {
	mu         sync.RWMutex
	authFn     func(clientID, user, pass string) bool
	routes     []brokerRoute
	inProcSubs []brokerInProcSub
	clients    map[*brokerClient]struct{}
	retained   map[string][]byte
	listeners  []net.Listener
	closed     bool
	nextSubID  atomic.Uint64
	nextMsgID  atomic.Uint32
}

// NewBroker creates a new MQTT v3.1.1 Broker.
func NewBroker(opts ...BrokerOption) *Broker {
	b := &Broker{
		clients:  make(map[*brokerClient]struct{}),
		retained: make(map[string][]byte),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	return b
}

// OnAuth sets the authentication callback for incoming CONNECT packets.
// Returning false causes the broker to reply with CONNACK code 5 (Not Authorized).
func (b *Broker) OnAuth(fn func(clientID, user, pass string) bool) *Broker {
	b.mu.Lock()
	b.authFn = fn
	b.mu.Unlock()
	return b
}

// Handle registers a server-side handler for messages matching topicFilter.
func (b *Broker) Handle(topicFilter string, h MessageHandler) {
	b.mu.Lock()
	b.routes = append(b.routes, brokerRoute{filter: topicFilter, handler: h})
	b.mu.Unlock()
}

// Subscribe registers an in-process subscriber for messages matching topicFilter
// and returns an unsubscribe function.
func (b *Broker) Subscribe(topicFilter string, h MessageHandler) (unsubscribe func()) {
	id := b.nextSubID.Add(1)
	b.mu.Lock()
	b.inProcSubs = append(b.inProcSubs, brokerInProcSub{
		id:      id,
		filter:  topicFilter,
		handler: h,
	})
	var retained []Message
	for topic, payload := range b.retained {
		if MatchTopic(topicFilter, topic) {
			cp := make([]byte, len(payload))
			copy(cp, payload)
			retained = append(retained, Message{Topic: topic, Payload: cp, Retain: true})
		}
	}
	b.mu.Unlock()

	for _, msg := range retained {
		h(msg)
	}

	return func() {
		b.mu.Lock()
		for i, s := range b.inProcSubs {
			if s.id == id {
				b.inProcSubs = append(b.inProcSubs[:i], b.inProcSubs[i+1:]...)
				break
			}
		}
		b.mu.Unlock()
	}
}

// Publish publishes a message from the server to all matching TCP subscribers,
// server-side Handle routes, and in-process Subscribers.
// If retain is true, a non-empty payload is stored as the retained message for topic;
// an empty payload clears any existing retained message for topic.
func (b *Broker) Publish(topic string, payload []byte, retain bool) {
	b.dispatch(Message{
		Topic:   topic,
		Payload: append([]byte(nil), payload...),
		Retain:  retain,
	})
}

func (b *Broker) dispatch(msg Message) {
	b.mu.Lock()
	if msg.Retain {
		if len(msg.Payload) == 0 {
			delete(b.retained, msg.Topic)
		} else {
			cp := make([]byte, len(msg.Payload))
			copy(cp, msg.Payload)
			b.retained[msg.Topic] = cp
		}
	}

	var routeHandlers []MessageHandler
	for _, r := range b.routes {
		if MatchTopic(r.filter, msg.Topic) {
			routeHandlers = append(routeHandlers, r.handler)
		}
	}

	var inProcHandlers []MessageHandler
	for _, s := range b.inProcSubs {
		if MatchTopic(s.filter, msg.Topic) {
			inProcHandlers = append(inProcHandlers, s.handler)
		}
	}

	clients := make([]*brokerClient, 0, len(b.clients))
	for c := range b.clients {
		clients = append(clients, c)
	}
	b.mu.Unlock()

	for _, h := range routeHandlers {
		h(msg)
	}
	for _, h := range inProcHandlers {
		h(msg)
	}
	for _, c := range clients {
		if qos, ok := c.matchSub(msg.Topic); ok {
			_ = c.sendPublish(msg.Topic, msg.Payload, qos, false)
		}
	}
}

// Listen binds to addr and serves incoming MQTT v3.1.1 TCP connections.
func (b *Broker) Listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return b.Serve(ln)
}

// Serve accepts and serves MQTT v3.1.1 connections on ln.
func (b *Broker) Serve(ln net.Listener) error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = ln.Close()
		return ErrMQTTClosed
	}
	b.listeners = append(b.listeners, ln)
	b.mu.Unlock()

	for {
		conn, err := ln.Accept()
		if err != nil {
			b.mu.RLock()
			closed := b.closed
			b.mu.RUnlock()
			if closed {
				return nil
			}
			return err
		}
		go b.handleConn(conn)
	}
}

// Close shuts down all listeners and active client connections.
func (b *Broker) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	listeners := b.listeners
	b.listeners = nil
	clients := make([]*brokerClient, 0, len(b.clients))
	for c := range b.clients {
		clients = append(clients, c)
	}
	b.mu.Unlock()

	var firstErr error
	for _, ln := range listeners {
		if err := ln.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, c := range clients {
		c.cleanDisc.Store(true)
		_ = c.conn.Close()
	}
	return firstErr
}

// SSEHandler returns a KilatGo HTTP handler that streams matching MQTT messages
// over Server-Sent Events (text/event-stream).
func (b *Broker) SSEHandler(topicFilter string) kilat.Handler {
	return func(c *kilat.Ctx) error {
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		c.Writer.WriteHeader(http.StatusOK)
		if flusher, ok := c.Writer.(http.Flusher); ok {
			flusher.Flush()
		}

		msgCh := make(chan Message, 64)
		unsub := b.Subscribe(topicFilter, func(msg Message) {
			select {
			case msgCh <- msg:
			default:
			}
		})
		defer unsub()

		ctx := c.Request.Context()
		for {
			select {
			case <-ctx.Done():
				return nil
			case msg := <-msgCh:
				envelope := struct {
					Topic   string `json:"topic"`
					Payload string `json:"payload"`
					Retain  bool   `json:"retain,omitempty"`
				}{
					Topic:   msg.Topic,
					Payload: string(msg.Payload),
					Retain:  msg.Retain,
				}
				data, err := json.Marshal(envelope)
				if err != nil {
					continue
				}
				if _, err := fmt.Fprintf(c.Writer, "event: message\ndata: %s\n\n", data); err != nil {
					return nil
				}
				if flusher, ok := c.Writer.(http.Flusher); ok {
					flusher.Flush()
				}
			}
		}
	}
}

// BridgeHTTP mounts an SSE endpoint on app at ssePath that streams MQTT messages
// matching topicFilter.
func (b *Broker) BridgeHTTP(app *kilat.App, ssePath string, topicFilter string) {
	app.GET(ssePath, b.SSEHandler(topicFilter))
}

func (b *Broker) handleConn(conn net.Conn) {
	defer conn.Close()

	pktType, _, body, err := readMQTTPacket(conn)
	if err != nil || pktType != mqttCONNECT {
		return
	}

	protoName, rest, err := readMQTTString(body)
	if err != nil || (protoName != "MQTT" && protoName != "MQIsdp") || len(rest) < 4 {
		_ = writeMQTTPacket(conn, mqttCONNACK, 0, []byte{0, ConnRefusedProtocol})
		return
	}
	_ = rest[0] // protocol level
	connectFlags := rest[1]
	_ = binary.BigEndian.Uint16(rest[2:4]) // keepAlive
	rest = rest[4:]

	clientID, rest, err := readMQTTString(rest)
	if err != nil {
		return
	}

	var willTopic string
	var willMsg []byte
	willFlag := connectFlags&0x04 != 0
	willQoS := (connectFlags >> 3) & 0x03
	willRetain := connectFlags&0x20 != 0
	if willFlag {
		willTopic, rest, err = readMQTTString(rest)
		if err != nil {
			return
		}
		willMsg, rest, err = readMQTTBytes(rest)
		if err != nil {
			return
		}
	}

	var user, pass string
	if connectFlags&0x80 != 0 {
		user, rest, err = readMQTTString(rest)
		if err != nil {
			return
		}
	}
	if connectFlags&0x40 != 0 {
		pass, rest, err = readMQTTString(rest)
		if err != nil {
			return
		}
	}
	_ = rest

	b.mu.RLock()
	authFn := b.authFn
	b.mu.RUnlock()
	if authFn != nil && !authFn(clientID, user, pass) {
		_ = writeMQTTPacket(conn, mqttCONNACK, 0, []byte{0, ConnRefusedNotAuth})
		return
	}

	if err := writeMQTTPacket(conn, mqttCONNACK, 0, []byte{0, ConnAccepted}); err != nil {
		return
	}

	bc := &brokerClient{
		broker:    b,
		conn:      conn,
		clientID:  clientID,
		willTopic: willTopic,
		willMsg:   willMsg,
		willQoS:   willQoS,
		willRet:   willRetain,
	}

	b.mu.Lock()
	b.clients[bc] = struct{}{}
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		delete(b.clients, bc)
		b.mu.Unlock()

		if !bc.cleanDisc.Load() && bc.willTopic != "" {
			b.dispatch(Message{
				Topic:    bc.willTopic,
				Payload:  bc.willMsg,
				QoS:      bc.willQoS,
				Retain:   bc.willRet,
				ClientID: bc.clientID,
			})
		}
	}()

	for {
		pktType, flags, body, err := readMQTTPacket(conn)
		if err != nil {
			return
		}
		switch pktType {
		case mqttPUBLISH:
			qos := (flags >> 1) & 0x03
			retain := flags&0x01 != 0
			dup := flags&0x08 != 0
			topic, rest, err := readMQTTString(body)
			if err != nil {
				return
			}
			var pktID uint16
			if qos > 0 {
				if len(rest) < 2 {
					return
				}
				pktID = binary.BigEndian.Uint16(rest[:2])
				rest = rest[2:]
			}
			payload := make([]byte, len(rest))
			copy(payload, rest)

			if qos == 1 {
				var ack [2]byte
				binary.BigEndian.PutUint16(ack[:], pktID)
				if err := bc.writePacket(mqttPUBACK, 0, ack[:]); err != nil {
					return
				}
			}

			b.dispatch(Message{
				Topic:    topic,
				Payload:  payload,
				QoS:      qos,
				Retain:   retain,
				Dup:      dup,
				ClientID: bc.clientID,
			})

		case mqttSUBSCRIBE:
			if len(body) < 2 {
				return
			}
			pktID := binary.BigEndian.Uint16(body[:2])
			rest := body[2:]
			var returnCodes []byte
			var newFilters []string
			for len(rest) > 0 {
				var filter string
				filter, rest, err = readMQTTString(rest)
				if err != nil || len(rest) < 1 {
					return
				}
				reqQoS := rest[0] & 0x03
				rest = rest[1:]
				if reqQoS > 1 {
					reqQoS = 1
				}
				bc.addSub(filter, reqQoS)
				newFilters = append(newFilters, filter)
				returnCodes = append(returnCodes, reqQoS)
			}
			ack := make([]byte, 2+len(returnCodes))
			binary.BigEndian.PutUint16(ack[:2], pktID)
			copy(ack[2:], returnCodes)
			if err := bc.writePacket(mqttSUBACK, 0, ack); err != nil {
				return
			}

			// Deliver matching retained messages.
			b.mu.RLock()
			var retained []Message
			for topic, payload := range b.retained {
				for _, f := range newFilters {
					if MatchTopic(f, topic) {
						cp := make([]byte, len(payload))
						copy(cp, payload)
						retained = append(retained, Message{Topic: topic, Payload: cp, Retain: true})
						break
					}
				}
			}
			b.mu.RUnlock()
			for _, msg := range retained {
				_ = bc.sendPublish(msg.Topic, msg.Payload, 0, true)
			}

		case mqttUNSUBSCRIBE:
			if len(body) < 2 {
				return
			}
			pktID := binary.BigEndian.Uint16(body[:2])
			rest := body[2:]
			for len(rest) > 0 {
				var filter string
				filter, rest, err = readMQTTString(rest)
				if err != nil {
					return
				}
				bc.removeSub(filter)
			}
			var ack [2]byte
			binary.BigEndian.PutUint16(ack[:], pktID)
			if err := bc.writePacket(mqttUNSUBACK, 0, ack[:]); err != nil {
				return
			}

		case mqttPINGREQ:
			if err := bc.writePacket(mqttPINGRESP, 0, nil); err != nil {
				return
			}

		case mqttDISCONNECT:
			bc.cleanDisc.Store(true)
			return
		}
	}
}

func (c *brokerClient) writePacket(pktType byte, flags byte, body []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeMQTTPacket(c.conn, pktType, flags, body)
}

func (c *brokerClient) sendPublish(topic string, payload []byte, qos byte, retain bool) error {
	var flags byte
	if retain {
		flags |= 0x01
	}
	flags |= (qos & 0x03) << 1

	body := make([]byte, 0, 2+len(topic)+2+len(payload))
	body = appendMQTTString(body, topic)
	if qos > 0 {
		id := uint16(c.broker.nextMsgID.Add(1))
		if id == 0 {
			id = uint16(c.broker.nextMsgID.Add(1))
		}
		body = binary.BigEndian.AppendUint16(body, id)
	}
	body = append(body, payload...)
	return c.writePacket(mqttPUBLISH, flags, body)
}

func (c *brokerClient) addSub(filter string, qos byte) {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()
	for i := range c.subs {
		if c.subs[i].filter == filter {
			c.subs[i].qos = qos
			return
		}
	}
	c.subs = append(c.subs, brokerSub{filter: filter, qos: qos})
}

func (c *brokerClient) removeSub(filter string) {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()
	for i := range c.subs {
		if c.subs[i].filter == filter {
			c.subs = append(c.subs[:i], c.subs[i+1:]...)
			return
		}
	}
}

func (c *brokerClient) matchSub(topic string) (byte, bool) {
	c.subsMu.RLock()
	defer c.subsMu.RUnlock()
	for _, s := range c.subs {
		if MatchTopic(s.filter, topic) {
			return s.qos, true
		}
	}
	return 0, false
}

// --- Client ---

// ClientOption configures an MQTT Client created with Dial.
type ClientOption func(*clientConfig)

type clientConfig struct {
	user         string
	pass         string
	willTopic    string
	willPayload  []byte
	willQoS      byte
	willRetain   bool
	cleanSession bool
	keepAlive    time.Duration
}

// WithCredentials sets the MQTT CONNECT username and password.
func WithCredentials(user, pass string) ClientOption {
	return func(c *clientConfig) {
		c.user = user
		c.pass = pass
	}
}

// WithWill configures the MQTT Last Will & Testament (LWT).
func WithWill(topic string, payload []byte, qos byte, retain bool) ClientOption {
	return func(c *clientConfig) {
		c.willTopic = topic
		c.willPayload = append([]byte(nil), payload...)
		c.willQoS = qos
		c.willRetain = retain
	}
}

// WithCleanSession sets the CleanSession flag on CONNECT (default true).
func WithCleanSession(clean bool) ClientOption {
	return func(c *clientConfig) {
		c.cleanSession = clean
	}
}

// WithKeepAlive sets the MQTT keep-alive interval (default 30s).
func WithKeepAlive(d time.Duration) ClientOption {
	return func(c *clientConfig) {
		c.keepAlive = d
	}
}

type clientSub struct {
	filter  string
	handler MessageHandler
}

// Client is a lightweight MQTT v3.1.1 TCP client.
type Client struct {
	conn      net.Conn
	clientID  string
	writeMu   sync.Mutex
	subsMu    sync.RWMutex
	subs      []clientSub
	pendingMu sync.Mutex
	pending   map[uint16]chan byte
	pingCh    chan struct{}
	nextID    atomic.Uint32
	closed    atomic.Bool
	done      chan struct{}
}

func buildClientConfig(opts []ClientOption) clientConfig {
	cfg := clientConfig{
		cleanSession: true,
		keepAlive:    30 * time.Second,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// Dial connects to an MQTT v3.1.1 broker at addr and performs the CONNECT/CONNACK handshake.
func Dial(addr, clientID string, opts ...ClientOption) (*Client, error) {
	cfg := buildClientConfig(opts)
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return dialWithConn(conn, clientID, cfg)
}

func dialWithConn(conn net.Conn, clientID string, cfg clientConfig) (*Client, error) {

	var flags byte
	if cfg.cleanSession {
		flags |= 0x02
	}
	if cfg.willTopic != "" {
		flags |= 0x04
		flags |= (cfg.willQoS & 0x03) << 3
		if cfg.willRetain {
			flags |= 0x20
		}
	}
	if cfg.user != "" {
		flags |= 0x80
	}
	if cfg.pass != "" {
		flags |= 0x40
	}

	var body []byte
	body = appendMQTTString(body, "MQTT")
	body = append(body, 4) // protocol level 4 = MQTT 3.1.1
	body = append(body, flags)
	body = binary.BigEndian.AppendUint16(body, uint16(cfg.keepAlive.Seconds()))
	body = appendMQTTString(body, clientID)
	if cfg.willTopic != "" {
		body = appendMQTTString(body, cfg.willTopic)
		body = appendMQTTBytes(body, cfg.willPayload)
	}
	if cfg.user != "" {
		body = appendMQTTString(body, cfg.user)
	}
	if cfg.pass != "" {
		body = appendMQTTString(body, cfg.pass)
	}

	if err := writeMQTTPacket(conn, mqttCONNECT, 0, body); err != nil {
		_ = conn.Close()
		return nil, err
	}

	pktType, _, ackBody, err := readMQTTPacket(conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if pktType != mqttCONNACK || len(ackBody) < 2 {
		_ = conn.Close()
		return nil, ErrMQTTProtocol
	}
	if ackBody[1] != ConnAccepted {
		_ = conn.Close()
		if ackBody[1] == ConnRefusedNotAuth || ackBody[1] == ConnRefusedBadAuth {
			return nil, fmt.Errorf("%w: code %d", ErrMQTTAuth, ackBody[1])
		}
		return nil, fmt.Errorf("iot/mqtt: connection refused (code %d)", ackBody[1])
	}

	c := &Client{
		conn:     conn,
		clientID: clientID,
		pending:  make(map[uint16]chan byte),
		pingCh:   make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func (c *Client) readLoop() {
	defer close(c.done)
	br := bufio.NewReader(c.conn)
	for {
		pktType, flags, body, err := readMQTTPacket(br)
		if err != nil {
			return
		}
		switch pktType {
		case mqttPUBLISH:
			qos := (flags >> 1) & 0x03
			retain := flags&0x01 != 0
			dup := flags&0x08 != 0
			topic, rest, err := readMQTTString(body)
			if err != nil {
				return
			}
			var pktID uint16
			if qos > 0 {
				if len(rest) < 2 {
					return
				}
				pktID = binary.BigEndian.Uint16(rest[:2])
				rest = rest[2:]
			}
			payload := make([]byte, len(rest))
			copy(payload, rest)

			if qos == 1 {
				var ack [2]byte
				binary.BigEndian.PutUint16(ack[:], pktID)
				_ = c.writePacket(mqttPUBACK, 0, ack[:])
			}

			msg := Message{
				Topic:   topic,
				Payload: payload,
				QoS:     qos,
				Retain:  retain,
				Dup:     dup,
			}
			c.subsMu.RLock()
			var handlers []MessageHandler
			for _, s := range c.subs {
				if MatchTopic(s.filter, topic) {
					handlers = append(handlers, s.handler)
				}
			}
			c.subsMu.RUnlock()
			for _, h := range handlers {
				h(msg)
			}

		case mqttPUBACK, mqttUNSUBACK:
			if len(body) >= 2 {
				pktID := binary.BigEndian.Uint16(body[:2])
				c.resolvePending(pktID, 0)
			}

		case mqttSUBACK:
			if len(body) >= 3 {
				pktID := binary.BigEndian.Uint16(body[:2])
				c.resolvePending(pktID, body[2])
			}

		case mqttPINGRESP:
			select {
			case c.pingCh <- struct{}{}:
			default:
			}
		}
	}
}

func (c *Client) allocPacketID() (uint16, chan byte) {
	id := uint16(c.nextID.Add(1))
	if id == 0 {
		id = uint16(c.nextID.Add(1))
	}
	ch := make(chan byte, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()
	return id, ch
}

func (c *Client) resolvePending(id uint16, code byte) {
	c.pendingMu.Lock()
	ch, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()
	if ok {
		ch <- code
	}
}

func (c *Client) writePacket(pktType byte, flags byte, body []byte) error {
	if c.closed.Load() {
		return ErrMQTTClosed
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeMQTTPacket(c.conn, pktType, flags, body)
}

// Publish sends a PUBLISH packet to the broker. For qos == 1, it waits for PUBACK.
func (c *Client) Publish(topic string, payload []byte, qos byte, retain bool) error {
	var flags byte
	if retain {
		flags |= 0x01
	}
	flags |= (qos & 0x03) << 1

	body := make([]byte, 0, 2+len(topic)+2+len(payload))
	body = appendMQTTString(body, topic)

	var ackCh chan byte
	var pktID uint16
	if qos > 0 {
		pktID, ackCh = c.allocPacketID()
		body = binary.BigEndian.AppendUint16(body, pktID)
	}
	body = append(body, payload...)

	if err := c.writePacket(mqttPUBLISH, flags, body); err != nil {
		if ackCh != nil {
			c.resolvePending(pktID, 0)
		}
		return err
	}
	if qos > 0 {
		select {
		case <-ackCh:
			return nil
		case <-c.done:
			return ErrMQTTClosed
		case <-time.After(5 * time.Second):
			return errors.New("iot/mqtt: PUBACK timeout")
		}
	}
	return nil
}

// Subscribe sends a SUBSCRIBE packet and registers h for incoming messages matching topicFilter.
func (c *Client) Subscribe(topicFilter string, qos byte, h MessageHandler) error {
	c.subsMu.Lock()
	c.subs = append(c.subs, clientSub{filter: topicFilter, handler: h})
	c.subsMu.Unlock()

	pktID, ackCh := c.allocPacketID()
	body := make([]byte, 0, 2+2+len(topicFilter)+1)
	body = binary.BigEndian.AppendUint16(body, pktID)
	body = appendMQTTString(body, topicFilter)
	body = append(body, qos&0x03)

	if err := c.writePacket(mqttSUBSCRIBE, 0x02, body); err != nil {
		return err
	}
	select {
	case code := <-ackCh:
		if code == 0x80 {
			return errors.New("iot/mqtt: subscription rejected")
		}
		return nil
	case <-c.done:
		return ErrMQTTClosed
	case <-time.After(5 * time.Second):
		return errors.New("iot/mqtt: SUBACK timeout")
	}
}

// Unsubscribe sends an UNSUBSCRIBE packet and removes local handlers for topicFilter.
func (c *Client) Unsubscribe(topicFilter string) error {
	c.subsMu.Lock()
	for i := 0; i < len(c.subs); {
		if c.subs[i].filter == topicFilter {
			c.subs = append(c.subs[:i], c.subs[i+1:]...)
		} else {
			i++
		}
	}
	c.subsMu.Unlock()

	pktID, ackCh := c.allocPacketID()
	body := make([]byte, 0, 2+2+len(topicFilter))
	body = binary.BigEndian.AppendUint16(body, pktID)
	body = appendMQTTString(body, topicFilter)

	if err := c.writePacket(mqttUNSUBSCRIBE, 0x02, body); err != nil {
		return err
	}
	select {
	case <-ackCh:
		return nil
	case <-c.done:
		return ErrMQTTClosed
	case <-time.After(5 * time.Second):
		return errors.New("iot/mqtt: UNSUBACK timeout")
	}
}

// Ping sends a PINGREQ and waits for PINGRESP.
func (c *Client) Ping() error {
	if err := c.writePacket(mqttPINGREQ, 0, nil); err != nil {
		return err
	}
	select {
	case <-c.pingCh:
		return nil
	case <-c.done:
		return ErrMQTTClosed
	case <-time.After(5 * time.Second):
		return errors.New("iot/mqtt: PINGRESP timeout")
	}
}

// Close sends a clean DISCONNECT packet and closes the underlying TCP connection.
func (c *Client) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	c.writeMu.Lock()
	_ = writeMQTTPacket(c.conn, mqttDISCONNECT, 0, nil)
	c.writeMu.Unlock()
	err := c.conn.Close()
	<-c.done
	return err
}

// Abort closes the TCP connection immediately without sending DISCONNECT,
// which triggers the broker's Last Will & Testament (LWT) if configured.
func (c *Client) Abort() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	err := c.conn.Close()
	<-c.done
	return err
}
