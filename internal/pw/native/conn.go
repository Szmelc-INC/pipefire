package native

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

// Core and registry opcodes (pipewire/core.h, protocol version 3).
const (
	coreHello        = 1
	coreSync         = 2
	corePong         = 3
	coreGetRegistry  = 5
	coreCreateObject = 6
	coreDestroy      = 7

	coreEvInfo       = 0
	coreEvDone       = 1
	coreEvPing       = 2
	coreEvError      = 3
	coreEvRemoveID   = 4
	coreEvBoundID    = 5
	coreEvBoundProps = 8

	clientUpdateProperties = 2

	registryBind    = 1
	registryDestroy = 2

	registryEvGlobal       = 0
	registryEvGlobalRemove = 1

	// Methods and events shared by Node, Device and Port.
	objEnumParams = 2
	objSetParam   = 3
	objEvInfo     = 0
	objEvParam    = 1

	metadataSetProperty = 1
	metadataEvProperty  = 0

	versionCore     = 4
	versionRegistry = 3

	coreID   uint32 = 0
	clientID uint32 = 1

	hdrSize   = 16
	maxMsg    = 0xffffff
	asyncBit  = 0x40000000
	asyncMask = 0x3fffffff
	maxFds    = 28
)

// Error is an error event sent by the server for one of our objects.
type Error struct {
	ID      uint32 // proxy id the error is about
	Seq     int32
	Res     int32 // negative errno
	Message string
}

func (e *Error) Error() string {
	if e.Res < 0 {
		return fmt.Sprintf("%s: %s", e.Message, syscall.Errno(-e.Res))
	}
	return e.Message
}

// Errno returns the errno of the error (positive), e.g. syscall.ESTALE.
func (e *Error) Errno() syscall.Errno {
	if e.Res < 0 {
		return syscall.Errno(-e.Res)
	}
	return 0
}

// ErrClosed is returned once the connection is gone (daemon restarted).
var ErrClosed = errors.New("pipewire connection closed")

// handler receives the events of one proxy. It runs on the reader goroutine
// and must not block.
type handler func(op uint8, body Pod)

// Conn is one native-protocol connection. It is safe for concurrent use.
type Conn struct {
	uc   *net.UnixConn
	Path string

	wmu sync.Mutex // serialises writes and the outgoing seq
	seq uint32

	mu       sync.Mutex
	handlers map[uint32]handler
	waiters  map[uint32]chan struct{}
	watches  map[*Op]struct{}
	bound    map[uint32]uint32 // proxy id -> global id (bound_id)
	ids      idAlloc
	recvGen  uint64
	sentGen  uint64
	coreInfo Struct
	err      error
	closed   chan struct{}
}

// idAlloc hands out proxy ids like libpipewire's pw_map: the server inserts
// our resources at the ids we pick and refuses one past its map's end, so ids
// are sequential and an id is reused only after the server's remove_id.
type idAlloc struct {
	next uint32
	free []uint32
}

func (a *idAlloc) get() uint32 {
	if n := len(a.free); n > 0 {
		id := a.free[n-1]
		a.free = a.free[:n-1]
		return id
	}
	id := a.next
	a.next++
	return id
}

func (a *idAlloc) put(id uint32) {
	if id > clientID && id < a.next {
		a.free = append(a.free, id)
	}
}

// Dial connects to the first reachable socket of paths.
func Dial(ctx context.Context, paths []string) (*Conn, error) {
	var errs []error
	for _, p := range paths {
		d := net.Dialer{}
		c, err := d.DialContext(ctx, "unix", p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		return newConn(c.(*net.UnixConn), p), nil
	}
	if len(errs) == 0 {
		return nil, errors.New("no PipeWire socket to try")
	}
	return nil, fmt.Errorf("cannot reach PipeWire: %w", errors.Join(errs...))
}

func newConn(uc *net.UnixConn, path string) *Conn {
	c := &Conn{
		uc:       uc,
		Path:     path,
		handlers: map[uint32]handler{},
		waiters:  map[uint32]chan struct{}{},
		watches:  map[*Op]struct{}{},
		bound:    map[uint32]uint32{},
		ids:      idAlloc{next: clientID + 1},
		closed:   make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// Close shuts the connection down.
func (c *Conn) Close() error {
	c.fail(ErrClosed)
	return c.uc.Close()
}

// Err returns the reason the connection died, or nil while it is alive.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Conn) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err = err
	close(c.closed)
}

// NewID allocates a proxy id and registers h for its events.
func (c *Conn) NewID(h handler) uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := c.ids.get()
	if h != nil {
		c.handlers[id] = h
	}
	return id
}

// Handle (re)registers h for proxy id.
func (c *Conn) Handle(id uint32, h handler) {
	c.mu.Lock()
	c.handlers[id] = h
	c.mu.Unlock()
}

// BoundID returns the global id the server bound proxy id to.
func (c *Conn) BoundID(id uint32) (uint32, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g, ok := c.bound[id]
	return g, ok
}

// CoreInfo returns the last core info event body.
func (c *Conn) CoreInfo() Struct {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.coreInfo
}

// Send writes one message for proxy id; body builds the payload from the
// message's seq (sync and enum_params carry it). It returns that seq.
func (c *Conn) Send(id uint32, op uint8, body func(seq uint32) Pod) (uint32, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.Err(); err != nil {
		return 0, err
	}
	seq := c.seq
	c.seq = (c.seq + 1) & asyncMask
	payload := Marshal(body(seq))

	// Protocol v3 footer: tell the server which registry generation we have
	// seen, so it can refuse ids that were reused since (ESTALE).
	c.mu.Lock()
	gen := c.recvGen
	if gen != c.sentGen {
		c.sentGen = gen
		payload = append(payload, Marshal(Struct{ID(0), Struct{Long(int64(gen))}})...)
	}
	c.mu.Unlock()

	if len(payload) > maxMsg {
		return 0, fmt.Errorf("message too large (%d bytes)", len(payload))
	}
	msg := make([]byte, 0, hdrSize+len(payload))
	msg = le.AppendUint32(msg, id)
	msg = le.AppendUint32(msg, uint32(op)<<24|uint32(len(payload)))
	msg = le.AppendUint32(msg, seq)
	msg = le.AppendUint32(msg, 0)
	msg = append(msg, payload...)
	if _, err := c.uc.Write(msg); err != nil {
		c.fail(fmt.Errorf("%w: %v", ErrClosed, err))
		return 0, err
	}
	return seq, nil
}

// Sync waits until the server has processed everything sent so far.
func (c *Conn) Sync(ctx context.Context) error {
	ch := make(chan struct{})
	var key uint32
	_, err := c.Send(coreID, coreSync, func(seq uint32) Pod {
		key = seq | asyncBit
		c.mu.Lock()
		c.waiters[key] = ch
		c.mu.Unlock()
		return Struct{Int(int32(coreID)), Int(int32(key))}
	})
	if err != nil {
		return err
	}
	defer func() {
		c.mu.Lock()
		delete(c.waiters, key)
		c.mu.Unlock()
	}()
	select {
	case <-ch:
		return nil
	case <-c.closed:
		return c.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Op groups requests so errors the server reports for them are collected.
type Op struct {
	c    *Conn
	ids  map[uint32]bool
	seqs map[uint32]bool
	errs []*Error
}

// Begin starts collecting errors for the requests sent through the Op.
func (c *Conn) Begin() *Op {
	o := &Op{c: c, ids: map[uint32]bool{}, seqs: map[uint32]bool{}}
	c.mu.Lock()
	c.watches[o] = struct{}{}
	c.mu.Unlock()
	return o
}

// Watch also collects errors about proxy id (e.g. a new bind).
func (o *Op) Watch(id uint32) {
	o.c.mu.Lock()
	o.ids[id] = true
	o.c.mu.Unlock()
}

// Send sends a request as part of the Op.
func (o *Op) Send(id uint32, op uint8, body func(seq uint32) Pod) error {
	o.Watch(id)
	seq, err := o.c.Send(id, op, body)
	if err == nil {
		o.c.mu.Lock()
		o.seqs[seq] = true
		o.c.mu.Unlock()
	}
	return err
}

// End syncs and returns the first error reported for the Op's requests.
func (o *Op) End(ctx context.Context) error {
	err := o.c.Sync(ctx)
	o.c.mu.Lock()
	delete(o.c.watches, o)
	errs := o.errs
	o.c.mu.Unlock()
	if len(errs) > 0 {
		return errs[0]
	}
	return err
}

// Errors returns the errors collected so far (without ending the Op).
func (o *Op) Errors() []*Error {
	o.c.mu.Lock()
	defer o.c.mu.Unlock()
	return append([]*Error(nil), o.errs...)
}

func (c *Conn) readLoop() {
	var data []byte
	var fds []int
	buf := make([]byte, 1<<16)
	oob := make([]byte, syscall.CmsgSpace(maxFds*4))
	defer func() {
		for _, fd := range fds {
			syscall.Close(fd)
		}
	}()
	for {
		n, oobn, _, _, err := c.uc.ReadMsgUnix(buf, oob)
		if oobn > 0 {
			fds = append(fds, parseRights(oob[:oobn])...)
		}
		if n > 0 {
			data = append(data, buf[:n]...)
		}
		for len(data) >= hdrSize {
			size := int(le.Uint32(data[4:]) & maxMsg)
			if len(data) < hdrSize+size {
				break
			}
			id := le.Uint32(data)
			op := uint8(le.Uint32(data[4:]) >> 24)
			nfds := int(le.Uint32(data[12:]))
			// We never use passed fds (shared memory for streams): close them.
			for i := 0; i < nfds && len(fds) > 0; i++ {
				syscall.Close(fds[0])
				fds = fds[1:]
			}
			c.dispatch(id, op, data[hdrSize:hdrSize+size])
			data = data[hdrSize+size:]
		}
		if len(data) == 0 {
			data = nil // release the backing array between bursts
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				c.fail(ErrClosed)
			} else {
				c.fail(fmt.Errorf("%w: %v", ErrClosed, err))
			}
			return
		}
	}
}

func parseRights(oob []byte) []int {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	var out []int
	for _, m := range msgs {
		if fds, err := syscall.ParseUnixRights(&m); err == nil {
			out = append(out, fds...)
		}
	}
	return out
}

func (c *Conn) dispatch(id uint32, op uint8, msg []byte) {
	body, n, err := Unmarshal(msg)
	if err != nil {
		return // a malformed message is dropped, like libpipewire does
	}
	if n < len(msg) {
		if footer, _, err := Unmarshal(msg[n:]); err == nil {
			c.footer(footer)
		}
	}
	if id == coreID {
		c.coreEvent(op, body)
		return
	}
	c.mu.Lock()
	h := c.handlers[id]
	c.mu.Unlock()
	if h != nil {
		h(op, body)
	}
}

// footer reads Struct(Id opcode, Struct(...), ...); opcode 0 carries the
// server's registry generation.
func (c *Conn) footer(p Pod) {
	s, ok := p.(Struct)
	if !ok {
		return
	}
	for i := 0; i+1 < len(s); i += 2 {
		op, ok1 := s[i].(ID)
		args, ok2 := s[i+1].(Struct)
		if !ok1 || !ok2 || op != 0 || len(args) == 0 {
			continue
		}
		if g, ok := args[0].(Long); ok && g > 0 {
			c.mu.Lock()
			c.recvGen = max(c.recvGen, uint64(g))
			c.mu.Unlock()
		}
	}
}

func (c *Conn) coreEvent(op uint8, body Pod) {
	s, _ := body.(Struct)
	arg := func(i int) int32 {
		if i < len(s) {
			if v, ok := s[i].(Int); ok {
				return int32(v)
			}
		}
		return 0
	}
	switch op {
	case coreEvInfo:
		c.mu.Lock()
		c.coreInfo = s
		c.mu.Unlock()
	case coreEvDone:
		seq := uint32(arg(1))
		c.mu.Lock()
		ch := c.waiters[seq]
		delete(c.waiters, seq)
		c.mu.Unlock()
		if ch != nil {
			close(ch)
		}
	case coreEvPing:
		id, seq := arg(0), arg(1)
		go c.Send(coreID, corePong, func(uint32) Pod { return Struct{Int(id), Int(seq)} })
	case coreEvError:
		e := &Error{ID: uint32(arg(0)), Seq: arg(1), Res: arg(2)}
		if len(s) > 3 {
			if m, ok := s[3].(String); ok {
				e.Message = string(m)
			}
		}
		c.mu.Lock()
		for o := range c.watches {
			if o.ids[e.ID] || o.seqs[uint32(e.Seq)] {
				o.errs = append(o.errs, e)
			}
		}
		c.mu.Unlock()
	case coreEvRemoveID:
		id := uint32(arg(0))
		c.mu.Lock()
		delete(c.handlers, id)
		delete(c.bound, id)
		c.ids.put(id)
		c.mu.Unlock()
	case coreEvBoundID, coreEvBoundProps:
		c.mu.Lock()
		c.bound[uint32(arg(0))] = uint32(arg(1))
		c.mu.Unlock()
	}
}

// clientProps identifies PipeFire to the server and session manager.
func clientProps() map[string]string {
	host, _ := os.Hostname()
	exe, _ := os.Executable()
	bin := "pipefire"
	if exe != "" {
		bin = exe[lastSlash(exe)+1:]
	}
	return map[string]string{
		"application.name":           "PipeFire",
		"application.process.binary": bin,
		"application.process.id":     fmt.Sprint(os.Getpid()),
		"application.process.host":   host,
	}
}

func lastSlash(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}

// Dict encodes a property dictionary like push_dict: Struct(Int n, k, v...).
func Dict(m map[string]string) Struct {
	keys := sortedKeys(m)
	s := Struct{Int(int32(len(keys)))}
	for _, k := range keys {
		s = append(s, String(k), String(m[k]))
	}
	return s
}

// ParseDict decodes a push_dict Struct into a map.
func ParseDict(p Pod) map[string]string {
	s, ok := p.(Struct)
	if !ok || len(s) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, (len(s)-1)/2)
	for i := 1; i+1 < len(s); i += 2 {
		k, ok := s[i].(String)
		if !ok {
			continue
		}
		switch v := s[i+1].(type) {
		case String:
			out[string(k)] = string(v)
		case None:
			out[string(k)] = ""
		}
	}
	return out
}

// hello performs the connection handshake.
func (c *Conn) hello(ctx context.Context) error {
	if _, err := c.Send(coreID, coreHello, func(uint32) Pod { return Struct{Int(versionCore)} }); err != nil {
		return err
	}
	if _, err := c.Send(clientID, clientUpdateProperties, func(uint32) Pod {
		return Struct{Dict(clientProps())}
	}); err != nil {
		return err
	}
	return nil
}

// deadline gives ctx a default timeout when it has none.
func deadline(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}
