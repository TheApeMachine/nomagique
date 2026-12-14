package cluster

import (
	"context"
	"fmt"
	"net"
	"sync"

	capnp "capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc"
	"github.com/theapemachine/nomagique/physics/sensorium"
	"github.com/theapemachine/nomagique/physics/sensorium/cluster/proto"
	"golang.org/x/sync/errgroup"
)

type haloKey struct {
	kind proto.HaloKind
	side proto.Side
	tag  uint64
}

type partKey struct {
	side proto.Side
	tag  uint64
}

/*
PeerBus serves and consumes direct peer-to-peer Cap'n Proto RPC links between
+/-X slab neighbors using tagged deadlock-free mailboxes.
*/
type PeerBus struct {
	codec WireCodec
	mu    sync.Mutex

	rank        int
	ranks       int
	leftAddr    string
	rightAddr   string
	leftClient  proto.PeerLink
	rightClient proto.PeerLink
	hasLeft     bool
	hasRight    bool

	lis      net.Listener
	conns    []*rpc.Conn
	haloBox  map[haloKey]chan []byte
	partBox  map[partKey]chan *sensorium.State
	closed   bool
	wg       sync.WaitGroup
}

/*
Start initializes the peer listener on bindAddr (e.g. "127.0.0.1:0") and
returns the resolved TCP address for neighbor connections.
*/
func (p *PeerBus) Start(bindAddr string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.haloBox == nil {
		p.haloBox = make(map[haloKey]chan []byte)
		p.partBox = make(map[partKey]chan *sensorium.State)
	}
	lis, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return "", err
	}
	p.lis = lis
	srv := proto.PeerLink_ServerToClient(p)
	p.wg.Add(1)
	go p.acceptLoop(lis, capnp.Client(srv))
	return lis.Addr().String(), nil
}

func (p *PeerBus) acceptLoop(lis net.Listener, boot capnp.Client) {
	defer p.wg.Done()
	defer boot.Release()
	for {
		conn, err := lis.Accept()
		if err != nil {
			return
		}
		tr := p.codec.NewTransport(conn)
		rc := rpc.NewConn(tr, &rpc.Options{
			BootstrapClient: boot.AddRef(),
		})
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = rc.Close()
			return
		}
		p.conns = append(p.conns, rc)
		p.mu.Unlock()
	}
}

/*
Configure wires this rank's +/-X peer RPC connections. Single-rank topologies
keep nil neighbors and complete exchanges locally.
*/
func (p *PeerBus) Configure(ctx context.Context, rank, ranks int, leftAddr, rightAddr string) error {
	p.mu.Lock()
	p.closeClientsLocked()
	p.rank = rank
	p.ranks = ranks
	p.leftAddr = leftAddr
	p.rightAddr = rightAddr
	p.mu.Unlock()

	if ranks <= 1 {
		return nil
	}

	dial := func(addr string) (proto.PeerLink, *rpc.Conn, error) {
		var d net.Dialer
		nc, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return proto.PeerLink{}, nil, fmt.Errorf("cluster peer dial %s: %w", addr, err)
		}
		rc := rpc.NewConn(p.codec.NewTransport(nc), nil)
		cl := proto.PeerLink(rc.Bootstrap(ctx))
		return cl, rc, nil
	}

	lc, lr, err := dial(leftAddr)
	if err != nil {
		return err
	}
	var rcClient proto.PeerLink
	var rr *rpc.Conn
	if rightAddr == leftAddr {
		rcClient = proto.PeerLink(capnp.Client(lc).AddRef())
	} else {
		rcClient, rr, err = dial(rightAddr)
		if err != nil {
			capnp.Client(lc).Release()
			_ = lr.Close()
			return err
		}
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		capnp.Client(lc).Release()
		capnp.Client(rcClient).Release()
		_ = lr.Close()
		if rr != nil {
			_ = rr.Close()
		}
		return fmt.Errorf("cluster: peer bus closed")
	}
	p.leftClient = lc
	p.rightClient = rcClient
	p.hasLeft = true
	p.hasRight = true
	p.conns = append(p.conns, lr)
	if rr != nil {
		p.conns = append(p.conns, rr)
	}
	p.mu.Unlock()
	return nil
}

func (p *PeerBus) closeClientsLocked() {
	if p.hasLeft {
		capnp.Client(p.leftClient).Release()
		p.hasLeft = false
	}
	if p.hasRight {
		capnp.Client(p.rightClient).Release()
		p.hasRight = false
	}
}

func (p *PeerBus) Close() error {
	p.mu.Lock()
	p.closed = true
	lis := p.lis
	p.lis = nil
	p.closeClientsLocked()
	conns := append([]*rpc.Conn(nil), p.conns...)
	p.conns = nil
	p.mu.Unlock()

	if lis != nil {
		_ = lis.Close()
	}
	for _, rc := range conns {
		if rc != nil {
			_ = rc.Close()
		}
	}
	p.wg.Wait()
	return nil
}

/*
PushHalo receives a contiguous halo slab from an adjacent peer and signals any
matching local waiter.
*/
func (p *PeerBus) PushHalo(ctx context.Context, call proto.PeerLink_pushHalo) error {
	args := call.Args()
	raw, err := args.Payload()
	if err != nil {
		return err
	}
	buf := append([]byte(nil), raw...)
	key := haloKey{
		kind: args.Kind(),
		side: args.Side(),
		tag:  args.Tag(),
	}
	ch := p.haloChan(key)
	select {
	case ch <- buf:
	case <-ctx.Done():
		return ctx.Err()
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetOk(true)
	return nil
}

/*
PushParticles receives a migrating or boundary-ghost particle batch from an
adjacent peer.
*/
func (p *PeerBus) PushParticles(ctx context.Context, call proto.PeerLink_pushParticles) error {
	args := call.Args()
	ps, err := args.Particles()
	if err != nil {
		return err
	}
	st := p.codec.DecodeState(ps)
	key := partKey{
		side: args.Side(),
		tag:  args.Tag(),
	}
	ch := p.partChan(key)
	select {
	case ch <- st:
	case <-ctx.Done():
		return ctx.Err()
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetOk(true)
	return nil
}

func (p *PeerBus) haloChan(key haloKey) chan []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.haloBox == nil {
		p.haloBox = make(map[haloKey]chan []byte)
	}
	ch, ok := p.haloBox[key]
	if !ok {
		ch = make(chan []byte, 1)
		p.haloBox[key] = ch
	}
	return ch
}

func (p *PeerBus) waitHalo(ctx context.Context, key haloKey) ([]byte, error) {
	ch := p.haloChan(key)
	select {
	case data := <-ch:
		p.mu.Lock()
		if cur, ok := p.haloBox[key]; ok && cur == ch {
			delete(p.haloBox, key)
		}
		p.mu.Unlock()
		return data, nil
	case <-ctx.Done():
		p.mu.Lock()
		if cur, ok := p.haloBox[key]; ok && cur == ch && len(ch) == 0 {
			delete(p.haloBox, key)
		}
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (p *PeerBus) partChan(key partKey) chan *sensorium.State {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.partBox == nil {
		p.partBox = make(map[partKey]chan *sensorium.State)
	}
	ch, ok := p.partBox[key]
	if !ok {
		ch = make(chan *sensorium.State, 1)
		p.partBox[key] = ch
	}
	return ch
}

func (p *PeerBus) waitParticles(ctx context.Context, key partKey) (*sensorium.State, error) {
	ch := p.partChan(key)
	select {
	case st := <-ch:
		p.mu.Lock()
		if cur, ok := p.partBox[key]; ok && cur == ch {
			delete(p.partBox, key)
		}
		p.mu.Unlock()
		return st, nil
	case <-ctx.Done():
		p.mu.Lock()
		if cur, ok := p.partBox[key]; ok && cur == ch && len(ch) == 0 {
			delete(p.partBox, key)
		}
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (p *PeerBus) peerClients() (left, right proto.PeerLink, ranks int, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ranks <= 1 {
		return proto.PeerLink{}, proto.PeerLink{}, p.ranks, nil
	}
	if !p.hasLeft || !p.hasRight {
		return proto.PeerLink{}, proto.PeerLink{}, 0, fmt.Errorf("cluster peer bus rank %d not wired", p.rank)
	}
	return p.leftClient, p.rightClient, p.ranks, nil
}

func (p *PeerBus) sendHalo(ctx context.Context, target proto.PeerLink, kind proto.HaloKind, recvSide proto.Side, tag uint64, payload []byte) error {
	fut, rel := target.PushHalo(ctx, func(params proto.PeerLink_pushHalo_Params) error {
		params.SetKind(kind)
		params.SetSide(recvSide)
		params.SetTag(tag)
		return params.SetPayload(payload)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	if !res.Ok() {
		return fmt.Errorf("cluster: peer rejected halo kind=%d side=%d", kind, recvSide)
	}
	return nil
}

func (p *PeerBus) sendParticles(ctx context.Context, target proto.PeerLink, recvSide proto.Side, tag uint64, st *sensorium.State) error {
	fut, rel := target.PushParticles(ctx, func(params proto.PeerLink_pushParticles_Params) error {
		params.SetSide(recvSide)
		params.SetTag(tag)
		ps, err := params.NewParticles()
		if err != nil {
			return err
		}
		return p.codec.EncodeState(ps, st)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	if !res.Ok() {
		return fmt.Errorf("cluster: peer rejected particles side=%d", recvSide)
	}
	return nil
}

/*
ExchangeDepositRight sends our right deposit ghost plane to our right neighbor
(at Side_left) and receives our left neighbor's right deposit ghost plane.
*/
func (p *PeerBus) ExchangeDepositRight(ctx context.Context, tag uint64, rightGhost []float32) ([]float32, error) {
	_, right, ranks, err := p.peerClients()
	if err != nil || ranks <= 1 {
		return nil, err
	}
	var g errgroup.Group
	var leftRaw []byte
	g.Go(func() error {
		return p.sendHalo(ctx, right, proto.HaloKind_depositRightGhost, proto.Side_left, tag, p.codec.Float32sToBytes(rightGhost))
	})
	g.Go(func() error {
		var rErr error
		leftRaw, rErr = p.waitHalo(ctx, haloKey{kind: proto.HaloKind_depositRightGhost, side: proto.Side_left, tag: tag})
		return rErr
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return p.codec.BytesToFloat32s(leftRaw), nil
}

/*
ExchangeHalo swaps symmetric left/right X-halo payloads concurrently with +/-X
neighbors.
*/
func (p *PeerBus) ExchangeHalo(ctx context.Context, kind proto.HaloKind, tag uint64, leftBoundary, rightBoundary []float32) (leftHalo, rightHalo []float32, err error) {
	left, right, ranks, err := p.peerClients()
	if err != nil || ranks <= 1 {
		return nil, nil, err
	}
	var g errgroup.Group
	var leftRaw, rightRaw []byte
	g.Go(func() error {
		return p.sendHalo(ctx, left, kind, proto.Side_right, tag, p.codec.Float32sToBytes(leftBoundary))
	})
	g.Go(func() error {
		return p.sendHalo(ctx, right, kind, proto.Side_left, tag, p.codec.Float32sToBytes(rightBoundary))
	})
	g.Go(func() error {
		var wErr error
		leftRaw, wErr = p.waitHalo(ctx, haloKey{kind: kind, side: proto.Side_left, tag: tag})
		return wErr
	})
	g.Go(func() error {
		var wErr error
		rightRaw, wErr = p.waitHalo(ctx, haloKey{kind: kind, side: proto.Side_right, tag: tag})
		return wErr
	})
	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	return p.codec.BytesToFloat32s(leftRaw), p.codec.BytesToFloat32s(rightRaw), nil
}

/*
ExchangeParticles swaps symmetric left/right particle batches concurrently with
+/-X neighbors (used for both contact boundary ghosts and particle migration).
*/
func (p *PeerBus) ExchangeParticles(ctx context.Context, tag uint64, leftOut, rightOut *sensorium.State) (leftIn, rightIn *sensorium.State, err error) {
	left, right, ranks, err := p.peerClients()
	if err != nil || ranks <= 1 {
		return nil, nil, err
	}
	var g errgroup.Group
	g.Go(func() error {
		return p.sendParticles(ctx, left, proto.Side_right, tag, leftOut)
	})
	g.Go(func() error {
		return p.sendParticles(ctx, right, proto.Side_left, tag, rightOut)
	})
	g.Go(func() error {
		var wErr error
		leftIn, wErr = p.waitParticles(ctx, partKey{side: proto.Side_left, tag: tag})
		return wErr
	})
	g.Go(func() error {
		var wErr error
		rightIn, wErr = p.waitParticles(ctx, partKey{side: proto.Side_right, tag: tag})
		return wErr
	})
	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	return leftIn, rightIn, nil
}
