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
)

/*
NodeConfig configures a sensoriumd node daemon serving local Metal or CUDA GPUs
over Cap'n Proto RPC.
*/
type NodeConfig struct {
	BindAddr            string
	PeerBindHost        string
	AllowVirtualDevices bool
	VirtualDeviceCount  int
	Weights             []float64
}

/*
NodeDaemon implements NodeManager over Cap'n Proto, advertising discovered GPUs
and spawning isolated WorkerService instances with PeerBus endpoints.
*/
type NodeDaemon struct {
	mu      sync.Mutex
	codec   WireCodec
	catalog sensorium.DeviceCatalog
	cfg     NodeConfig

	devices     []sensorium.Device
	physicalIDs map[int]int

	lis      net.Listener
	addr     string
	peerHost string
	conns    []*rpc.Conn
	workers  []*WorkerService
	closed   bool
	wg       sync.WaitGroup
}

/*
Start discovers local GPUs, starts the Cap'n Proto NodeManager TCP listener,
and returns the resolved listen address.
*/
func (n *NodeDaemon) Start(cfg NodeConfig) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if cfg.BindAddr == "" {
		cfg.BindAddr = "127.0.0.1:0"
	}
	n.cfg = cfg
	n.discoverDevicesLocked()
	if len(n.devices) == 0 {
		return "", fmt.Errorf("cluster node: no GPU devices available")
	}

	lis, err := net.Listen("tcp", cfg.BindAddr)
	if err != nil {
		return "", err
	}
	n.lis = lis
	n.addr = lis.Addr().String()
	n.peerHost = n.resolvePeerHost(cfg.PeerBindHost, n.addr)

	boot := capnp.Client(proto.NodeManager_ServerToClient(n))
	n.wg.Add(1)
	go n.acceptLoop(lis, boot)
	return n.addr, nil
}

func (n *NodeDaemon) resolvePeerHost(explicit, listenAddr string) string {
	if explicit != "" {
		return explicit
	}
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil || host == "" || host == "0.0.0.0" || host == "::" {
		if ip := n.firstNonLoopbackIPv4(); ip != "" {
			return ip
		}
		return "127.0.0.1"
	}
	return host
}

func (n *NodeDaemon) firstNonLoopbackIPv4() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok || ipNet.IP == nil || ipNet.IP.IsLoopback() {
			continue
		}
		if v4 := ipNet.IP.To4(); v4 != nil && !v4.IsLinkLocalUnicast() {
			return v4.String()
		}
	}
	return ""
}

func (n *NodeDaemon) discoverDevicesLocked() {
	phys := n.catalog.Discover()
	n.physicalIDs = make(map[int]int)
	if len(phys) == 0 && n.cfg.AllowVirtualDevices {
		phys = []sensorium.Device{{
			ID:           0,
			Backend:      "virtual",
			Name:         "Virtual GPU 0",
			ComputeUnits: 1,
			Weight:       1,
		}}
	}
	out := make([]sensorium.Device, 0, max(len(phys), n.cfg.VirtualDeviceCount))
	for i, d := range phys {
		if i < len(n.cfg.Weights) && n.cfg.Weights[i] > 0 {
			d.Weight = n.cfg.Weights[i]
		} else if d.Weight <= 0 {
			d.Weight = n.catalog.DefaultWeight(d)
		}
		n.physicalIDs[d.ID] = d.ID
		out = append(out, d)
	}
	if n.cfg.AllowVirtualDevices && n.cfg.VirtualDeviceCount > len(out) && len(phys) > 0 {
		nextID := 0
		for _, d := range out {
			if d.ID >= nextID {
				nextID = d.ID + 1
			}
		}
		for len(out) < n.cfg.VirtualDeviceCount {
			idx := len(out)
			base := phys[idx%len(phys)]
			w := base.Weight
			if idx < len(n.cfg.Weights) && n.cfg.Weights[idx] > 0 {
				w = n.cfg.Weights[idx]
			} else if w <= 0 {
				w = 1
			}
			vd := sensorium.Device{
				ID:           nextID,
				Backend:      base.Backend,
				Name:         fmt.Sprintf("%s (virtual-%d)", base.Name, idx),
				MemoryBytes:  base.MemoryBytes,
				ComputeUnits: base.ComputeUnits,
				Weight:       w,
			}
			n.physicalIDs[vd.ID] = base.ID
			out = append(out, vd)
			nextID++
		}
	}
	n.devices = out
}

func (n *NodeDaemon) acceptLoop(lis net.Listener, boot capnp.Client) {
	defer n.wg.Done()
	defer boot.Release()
	for {
		conn, err := lis.Accept()
		if err != nil {
			return
		}
		tr := n.codec.NewTransport(conn)
		rc := rpc.NewConn(tr, &rpc.Options{
			BootstrapClient: boot.AddRef(),
		})
		n.mu.Lock()
		if n.closed {
			n.mu.Unlock()
			_ = rc.Close()
			return
		}
		n.conns = append(n.conns, rc)
		n.mu.Unlock()
	}
}

func (n *NodeDaemon) Addr() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.addr
}

func (n *NodeDaemon) Devices() []sensorium.Device {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]sensorium.Device(nil), n.devices...)
}

func (n *NodeDaemon) ListDevices(_ context.Context, call proto.NodeManager_listDevices) error {
	n.mu.Lock()
	devs := append([]sensorium.Device(nil), n.devices...)
	n.mu.Unlock()

	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	list, err := res.NewDevices(int32(len(devs)))
	if err != nil {
		return err
	}
	for i, d := range devs {
		item := list.At(i)
		item.SetId(int32(d.ID))
		if err := item.SetBackend(d.Backend); err != nil {
			return err
		}
		if err := item.SetName(d.Name); err != nil {
			return err
		}
		item.SetMemoryBytes(d.MemoryBytes)
		item.SetComputeUnits(d.ComputeUnits)
		item.SetWeight(d.Weight)
	}
	return nil
}

func (n *NodeDaemon) SpawnWorker(_ context.Context, call proto.NodeManager_spawnWorker) error {
	devID := int(call.Args().DeviceID())

	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		res, err := call.AllocResults()
		if err != nil {
			return err
		}
		se, err := res.NewErr()
		if err != nil {
			return err
		}
		return n.codec.EncodeError(se, fmt.Errorf("cluster node: daemon closed"))
	}
	physID, ok := n.physicalIDs[devID]
	peerHost := n.peerHost
	n.mu.Unlock()

	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if !ok {
		se, aErr := res.NewErr()
		if aErr != nil {
			return aErr
		}
		return n.codec.EncodeError(se, fmt.Errorf("cluster node: unknown device id %d", devID))
	}

	pb := &PeerBus{}
	peerAddr, err := pb.Start(net.JoinHostPort(peerHost, "0"))
	if err != nil {
		se, aErr := res.NewErr()
		if aErr != nil {
			return aErr
		}
		return n.codec.EncodeError(se, err)
	}

	ws := &WorkerService{
		peer:              pb,
		deviceOverride:    physID,
		hasDeviceOverride: true,
		onClose:           n.unregisterWorker,
	}

	n.mu.Lock()
	n.workers = append(n.workers, ws)
	n.mu.Unlock()

	if err := res.SetWorker(proto.Worker_ServerToClient(ws)); err != nil {
		ws.Shutdown()
		return err
	}
	if err := res.SetPeerAddr(peerAddr); err != nil {
		ws.Shutdown()
		return err
	}
	se, err := res.NewErr()
	if err != nil {
		return err
	}
	return n.codec.EncodeError(se, nil)
}

func (n *NodeDaemon) unregisterWorker(target *WorkerService) {
	if target == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for i, w := range n.workers {
		if w == target {
			last := len(n.workers) - 1
			n.workers[i] = n.workers[last]
			n.workers[last] = nil
			n.workers = n.workers[:last]
			return
		}
	}
}

func (n *NodeDaemon) Close() error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return nil
	}
	n.closed = true
	lis := n.lis
	n.lis = nil
	conns := append([]*rpc.Conn(nil), n.conns...)
	n.conns = nil
	workers := append([]*WorkerService(nil), n.workers...)
	n.workers = nil
	n.mu.Unlock()

	if lis != nil {
		_ = lis.Close()
	}
	for _, rc := range conns {
		if rc != nil {
			_ = rc.Close()
		}
	}
	for _, w := range workers {
		if w != nil {
			w.Shutdown()
		}
	}
	n.wg.Wait()
	return nil
}
