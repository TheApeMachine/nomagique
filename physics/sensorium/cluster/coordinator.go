package cluster

import (
	"context"
	"fmt"
	"math"
	"net"
	"sync"
	"time"

	capnp "capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc"
	"github.com/theapemachine/nomagique/physics/sensorium"
	"github.com/theapemachine/nomagique/physics/sensorium/cluster/proto"
	"golang.org/x/sync/errgroup"
)

/*
ClusterConfig configures a distributed ClusterManifold spanning heterogeneous
Metal and CUDA GPU workers connected over Cap'n Proto RPC and P2P PeerBus.
*/
type ClusterConfig struct {
	Endpoints []string
	GridX     int
	GridY     int
	GridZ     int
	Weights   []float64
	Timeout   time.Duration
}

type rankClient struct {
	conn     *rpc.Conn
	node     proto.NodeManager
	worker   proto.Worker
	assign   SlabAssignment
	peerAddr string
}

/*
ClusterManifold orchestrates heterogeneous multi-GPU / multi-machine execution
of the full coupled physics engine over Cap'n Proto.
*/
type ClusterManifold struct {
	mu          sync.RWMutex
	cfg         ClusterConfig
	codec       WireCodec
	part        Partitioner
	coll        Collective
	plan        SlabPlan
	controls    sensorium.PhysicsControls
	ranks       []rankClient
	conns       []*rpc.Conn
	nodes       []proto.NodeManager
	haloTag     uint64
	maxModes    int
	spacing     float64
	extent      [3]float64
	defaultDT   float64
	rngSeed     uint32
	macroSeed   uint32
	substepSeed uint32

	physicalTime          float64
	lastParticleEnergy    float64
	hasLastParticleEnergy bool
	dirtyParticles        bool

	state    *sensorium.State
	resident map[int64]int
	reading  sensorium.Reading
	health   sensorium.PhysicsHealth
}

func (m *ClusterManifold) context() (context.Context, context.CancelFunc) {
	timeout := m.cfg.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return context.WithTimeout(context.Background(), timeout)
}

func (m *ClusterManifold) nextTag() uint64 {
	m.haloTag++
	return m.haloTag
}

func (m *ClusterManifold) derivedModes(maxAxis int) int {
	bits := 0
	for shifted := maxAxis - 1; shifted > 0; shifted >>= 1 {
		bits++
	}
	if bits == 0 {
		return 1
	}
	return 1 << bits
}

/*
Open dials all configured Cap'n Proto node endpoints, discovers available GPUs,
partitions the global domain into weighted X-slabs, spawns per-GPU workers, and
wires +/-X P2P PeerBus rings.
*/
func (m *ClusterManifold) Open(cfg ClusterConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(cfg.Endpoints) == 0 {
		return fmt.Errorf("cluster: at least one node endpoint required")
	}
	if cfg.GridX <= 0 || cfg.GridY <= 0 || cfg.GridZ <= 0 {
		return fmt.Errorf("cluster: invalid global grid %dx%dx%d", cfg.GridX, cfg.GridY, cfg.GridZ)
	}
	m.cfg = cfg
	m.controls = sensorium.DefaultPhysicsControls()
	m.rngSeed = 1

	maxAxis := max(cfg.GridX, cfg.GridY, cfg.GridZ)
	m.spacing = 1.0 / float64(maxAxis)
	m.extent = [3]float64{
		float64(cfg.GridX) * m.spacing,
		float64(cfg.GridY) * m.spacing,
		float64(cfg.GridZ) * m.spacing,
	}
	m.maxModes = m.derivedModes(maxAxis)
	m.defaultDT = math.Min(0.18*m.spacing, 0.015)

	ctx, cancel := m.context()
	defer cancel()

	var slots []NodeSlot
	var slotManagers []proto.NodeManager
	weightIdx := 0

	for _, ep := range cfg.Endpoints {
		var d net.Dialer
		nc, err := d.DialContext(ctx, "tcp", ep)
		if err != nil {
			m.closeLocked()
			return fmt.Errorf("cluster dial %s: %w", ep, err)
		}
		rc := rpc.NewConn(m.codec.NewTransport(nc), nil)
		mgr := proto.NodeManager(rc.Bootstrap(ctx))
		m.conns = append(m.conns, rc)
		m.nodes = append(m.nodes, mgr)

		fut, rel := mgr.ListDevices(ctx, nil)
		res, err := fut.Struct()
		if err != nil {
			rel()
			m.closeLocked()
			return err
		}
		devList, err := res.Devices()
		if err != nil {
			rel()
			m.closeLocked()
			return err
		}
		for i := range devList.Len() {
			di := devList.At(i)
			backend, _ := di.Backend()
			name, _ := di.Name()
			w := di.Weight()
			if weightIdx < len(cfg.Weights) && cfg.Weights[weightIdx] > 0 {
				w = cfg.Weights[weightIdx]
			}
			slots = append(slots, NodeSlot{
				Endpoint: ep,
				Device: sensorium.Device{
					ID:           int(di.Id()),
					Backend:      backend,
					Name:         name,
					MemoryBytes:  di.MemoryBytes(),
					ComputeUnits: di.ComputeUnits(),
					Weight:       w,
				},
				Weight: w,
			})
			slotManagers = append(slotManagers, mgr)
			weightIdx++
		}
		rel()
	}

	plan, err := m.part.Build(cfg.GridX, cfg.GridY, cfg.GridZ, slots)
	if err != nil {
		m.closeLocked()
		return err
	}
	m.plan = plan
	m.ranks = make([]rankClient, len(plan.Slabs))

	for r, assign := range plan.Slabs {
		mgr := slotManagers[r]
		sc := m.part.SlabConfig(plan, r)
		fut, rel := mgr.SpawnWorker(ctx, func(p proto.NodeManager_spawnWorker_Params) error {
			p.SetDeviceID(int32(assign.DeviceID))
			sp, err := p.NewConfig()
			if err != nil {
				return err
			}
			m.codec.EncodeSlabConfig(sp, sc)
			return nil
		})
		res, sErr := fut.Struct()
		if sErr != nil {
			rel()
			m.closeLocked()
			return sErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			rel()
			m.closeLocked()
			return decErr
		}
		peerAddr, pErr := res.PeerAddr()
		if pErr != nil {
			rel()
			m.closeLocked()
			return pErr
		}
		wClient := res.Worker().AddRef()
		rel()
		m.ranks[r] = rankClient{
			node:     mgr,
			worker:   wClient,
			assign:   assign,
			peerAddr: peerAddr,
		}
	}

	nr := len(m.ranks)
	err = m.forEachRank(ctx, func(r int, rc rankClient) error {
		leftAddr := rc.peerAddr
		rightAddr := rc.peerAddr
		if nr > 1 {
			leftAddr = m.ranks[(r-1+nr)%nr].peerAddr
			rightAddr = m.ranks[(r+1)%nr].peerAddr
		}
		sc := m.part.SlabConfig(plan, r)
		fut, rel := rc.worker.Configure(ctx, func(p proto.Worker_configure_Params) error {
			cp, err := p.NewConfig()
			if err != nil {
				return err
			}
			m.codec.EncodeSlabConfig(cp, sc)
			tp, err := p.NewTopology()
			if err != nil {
				return err
			}
			if err := tp.SetLeftAddr(leftAddr); err != nil {
				return err
			}
			return tp.SetRightAddr(rightAddr)
		})
		defer rel()
		res, cErr := fut.Struct()
		if cErr != nil {
			return cErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	})
	if err != nil {
		m.closeLocked()
		return err
	}
	return nil
}

func (m *ClusterManifold) forEachRank(ctx context.Context, fn func(rank int, rc rankClient) error) error {
	var g errgroup.Group
	for r := range m.ranks {
		rank := r
		rc := m.ranks[r]
		g.Go(func() error {
			return fn(rank, rc)
		})
	}
	return g.Wait()
}

func (m *ClusterManifold) closeLocked() {
	for i := range m.ranks {
		if m.ranks[i].worker.IsValid() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			fut, rel := m.ranks[i].worker.Close(ctx, nil)
			_, _ = fut.Struct()
			rel()
			cancel()
			capnp.Client(m.ranks[i].worker).Release()
		}
	}
	m.ranks = nil
	for _, n := range m.nodes {
		if n.IsValid() {
			capnp.Client(n).Release()
		}
	}
	m.nodes = nil
	for _, c := range m.conns {
		if c != nil {
			_ = c.Close()
		}
	}
	m.conns = nil
}

func (m *ClusterManifold) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closeLocked()
	return nil
}

func (m *ClusterManifold) Grid() (int, int, int, float64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.plan.GlobalX, m.plan.GlobalY, m.plan.GlobalZ, m.spacing
}

func (m *ClusterManifold) DomainExtent() (float64, float64, float64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.extent[0], m.extent[1], m.extent[2]
}

func (m *ClusterManifold) State() *sensorium.State {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.state
}

func (m *ClusterManifold) Reading() sensorium.Reading {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.reading
}

func (m *ClusterManifold) Health() sensorium.PhysicsHealth {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.health
}

func (m *ClusterManifold) SetPhysicsControls(p sensorium.PhysicsControls) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx, cancel := m.context()
	defer cancel()
	if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.SetPhysics(ctx, func(params proto.Worker_setPhysics_Params) error {
			cp, err := params.NewControls()
			if err != nil {
				return err
			}
			return m.codec.EncodeControls(cp, p)
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return err
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		return err
	}
	m.controls = p
	return nil
}

func (m *ClusterManifold) SetSpectralGeometry(potential, metricVolume []float32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx, cancel := m.context()
	defer cancel()
	potBytes := m.codec.Float32sToBytes(potential)
	metBytes := m.codec.Float32sToBytes(metricVolume)
	return m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.SetSpectralGeometry(ctx, func(params proto.Worker_setSpectralGeometry_Params) error {
			if err := params.SetPotential(potBytes); err != nil {
				return err
			}
			return params.SetMetricVolume(metBytes)
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return err
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	})
}

func (m *ClusterManifold) AddBatch(incoming *sensorium.State) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mergeLocked(incoming)
}

func (m *ClusterManifold) Remove(contentIDs []int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	remaining := 0
	if m.state != nil {
		remaining = m.state.N
	}
	if len(contentIDs) == 0 {
		return remaining, nil
	}
	if m.state == nil {
		return 0, fmt.Errorf("cluster: cannot remove a particle from an empty domain")
	}
	if m.resident == nil {
		m.rebuildResidentIndexLocked()
	}
	departures := make(map[int64]struct{}, len(contentIDs))
	for _, cid := range contentIDs {
		if _, dup := departures[cid]; dup {
			return m.state.N, fmt.Errorf("cluster: duplicate departure content_id=%d", cid)
		}
		if _, ok := m.resident[cid]; !ok {
			return m.state.N, fmt.Errorf("cluster: departed content_id=%d is not resident", cid)
		}
		departures[cid] = struct{}{}
	}
	for _, cid := range contentIDs {
		idx := m.resident[cid]
		last := m.state.N - 1
		movedID := m.state.ContentIDs[last]
		m.removeStateRow(m.state, idx)
		delete(m.resident, cid)
		if idx != last {
			m.resident[movedID] = idx
		}
	}
	m.dirtyParticles = true
	return m.state.N, nil
}

func (m *ClusterManifold) rebuildResidentIndexLocked() {
	if m.state == nil {
		m.resident = nil
		return
	}
	m.resident = make(map[int64]int, m.state.N)
	for i := range m.state.N {
		m.resident[m.state.ContentIDs[i]] = i
	}
}

func (m *ClusterManifold) mergeLocked(incoming *sensorium.State) {
	if incoming == nil || incoming.N == 0 {
		return
	}
	if m.state == nil || m.state.N == 0 {
		m.state = m.cloneState(incoming)
		m.rebuildResidentIndexLocked()
		m.dirtyParticles = true
		return
	}
	if m.resident == nil {
		m.rebuildResidentIndexLocked()
	}
	for i := range incoming.N {
		cid := incoming.ContentIDs[i]
		if idx, seen := m.resident[cid]; seen {
			m.refreshStateRow(m.state, idx, incoming, i)
		} else {
			m.appendStateRow(m.state, incoming, i)
			m.resident[cid] = m.state.N - 1
		}
	}
	m.dirtyParticles = true
}

func (m *ClusterManifold) cloneState(src *sensorium.State) *sensorium.State {
	out := m.newEmptyState(src.N)
	for i := range src.N {
		m.appendStateRow(out, src, i)
	}
	return out
}

func (m *ClusterManifold) newEmptyState(capacity int) *sensorium.State {
	return &sensorium.State{
		Bytes:             make([]int64, 0, capacity),
		Seqs:              make([]int64, 0, capacity),
		TokenIDs:          make([]int64, 0, capacity),
		ContentIDs:        make([]int64, 0, capacity),
		Phase:             make([]float32, 0, capacity),
		Omega:             make([]float32, 0, capacity),
		Energy:            make([]float32, 0, capacity),
		Mass:              make([]float32, 0, capacity),
		Heat:              make([]float32, 0, capacity),
		MaterialEnergy:    make([]float32, 0, capacity),
		Amp:               make([]float32, 0, capacity),
		Pos:               make([]float32, 0, 3*capacity),
		Vel:               make([]float32, 0, 3*capacity),
		PilotVel:          make([]float32, 0, 3*capacity),
		CoherencePosition: make([]float32, 0, 3*capacity),
		PhasePotential:    make([]float32, 0, capacity),
		Clamped:           make([]bool, 0, capacity),
		Dark:              make([]bool, 0, capacity),
	}
}

func (m *ClusterManifold) appendStateRow(dst, src *sensorium.State, i int) {
	valOrZeroInt64 := func(s []int64, idx int) int64 {
		if idx < len(s) {
			return s[idx]
		}
		return 0
	}
	valOrZeroBool := func(s []bool, idx int) bool {
		if idx < len(s) {
			return s[idx]
		}
		return false
	}
	dst.Bytes = append(dst.Bytes, valOrZeroInt64(src.Bytes, i))
	dst.Seqs = append(dst.Seqs, valOrZeroInt64(src.Seqs, i))
	dst.TokenIDs = append(dst.TokenIDs, valOrZeroInt64(src.TokenIDs, i))
	dst.ContentIDs = append(dst.ContentIDs, valOrZeroInt64(src.ContentIDs, i))
	dst.Phase = append(dst.Phase, src.Phase[i])
	dst.Omega = append(dst.Omega, src.Omega[i])
	e := src.Energy[i]
	dst.Energy = append(dst.Energy, e)
	dst.Mass = append(dst.Mass, src.Mass[i])
	q := src.Heat[i]
	dst.Heat = append(dst.Heat, q)
	if len(src.MaterialEnergy) > i {
		dst.MaterialEnergy = append(dst.MaterialEnergy, src.MaterialEnergy[i])
	} else {
		k := 0.5 * float64(src.Mass[i]) * (float64(src.Vel[3*i])*float64(src.Vel[3*i]) + float64(src.Vel[3*i+1])*float64(src.Vel[3*i+1]) + float64(src.Vel[3*i+2])*float64(src.Vel[3*i+2]))
		dst.MaterialEnergy = append(dst.MaterialEnergy, float32(float64(q)+k))
	}
	if len(src.Amp) > i && src.Amp[i] != 0 {
		dst.Amp = append(dst.Amp, src.Amp[i])
	} else {
		dst.Amp = append(dst.Amp, float32(math.Sqrt(float64(e))))
	}
	dst.Pos = append(dst.Pos, src.Pos[3*i], src.Pos[3*i+1], src.Pos[3*i+2])
	dst.Vel = append(dst.Vel, src.Vel[3*i], src.Vel[3*i+1], src.Vel[3*i+2])
	if len(src.PilotVel) >= 3*i+3 {
		dst.PilotVel = append(dst.PilotVel, src.PilotVel[3*i], src.PilotVel[3*i+1], src.PilotVel[3*i+2])
	} else {
		dst.PilotVel = append(dst.PilotVel, 0, 0, 0)
	}
	if len(src.CoherencePosition) >= 3*i+3 {
		dst.CoherencePosition = append(dst.CoherencePosition, src.CoherencePosition[3*i], src.CoherencePosition[3*i+1], src.CoherencePosition[3*i+2])
	} else {
		dst.CoherencePosition = append(dst.CoherencePosition, src.Pos[3*i], src.Pos[3*i+1], src.Pos[3*i+2])
	}
	if len(src.PhasePotential) > i {
		dst.PhasePotential = append(dst.PhasePotential, src.PhasePotential[i])
	} else {
		dst.PhasePotential = append(dst.PhasePotential, 0)
	}
	dst.Clamped = append(dst.Clamped, valOrZeroBool(src.Clamped, i))
	dst.Dark = append(dst.Dark, valOrZeroBool(src.Dark, i))
	dst.N++
}

func (m *ClusterManifold) refreshStateRow(dst *sensorium.State, resident int, src *sensorium.State, idx int) {
	delta := float64(src.Heat[idx]) - float64(dst.Heat[resident])
	for a := range 3 {
		v := float64(dst.Vel[3*resident+a])
		delta += 0.5 * (float64(src.Mass[idx]) - float64(dst.Mass[resident])) * v * v
	}
	dst.MaterialEnergy[resident] = float32(float64(dst.MaterialEnergy[resident]) + delta)
	if idx < len(src.Bytes) {
		dst.Bytes[resident] = src.Bytes[idx]
	}
	if idx < len(src.Seqs) {
		dst.Seqs[resident] = src.Seqs[idx]
	}
	if idx < len(src.TokenIDs) {
		dst.TokenIDs[resident] = src.TokenIDs[idx]
	}
	dst.Phase[resident] = src.Phase[idx]
	dst.Omega[resident] = src.Omega[idx]
	dst.Energy[resident] = src.Energy[idx]
	dst.Amp[resident] = float32(math.Sqrt(float64(src.Energy[idx])))
	dst.Mass[resident] = src.Mass[idx]
	dst.Heat[resident] = src.Heat[idx]
	if idx < len(src.Clamped) {
		dst.Clamped[resident] = src.Clamped[idx]
	}
	if idx < len(src.Dark) {
		dst.Dark[resident] = src.Dark[idx]
	}
}

func (m *ClusterManifold) removeStateRow(st *sensorium.State, idx int) {
	last := st.N - 1
	if idx != last {
		st.Bytes[idx] = st.Bytes[last]
		st.Seqs[idx] = st.Seqs[last]
		st.TokenIDs[idx] = st.TokenIDs[last]
		st.ContentIDs[idx] = st.ContentIDs[last]
		st.Phase[idx] = st.Phase[last]
		st.Omega[idx] = st.Omega[last]
		st.Energy[idx] = st.Energy[last]
		st.Mass[idx] = st.Mass[last]
		st.Heat[idx] = st.Heat[last]
		if len(st.MaterialEnergy) == st.N {
			st.MaterialEnergy[idx] = st.MaterialEnergy[last]
		}
		st.Amp[idx] = st.Amp[last]
		if len(st.PhasePotential) == st.N {
			st.PhasePotential[idx] = st.PhasePotential[last]
		}
		st.Clamped[idx] = st.Clamped[last]
		st.Dark[idx] = st.Dark[last]
		for a := range 3 {
			st.Pos[3*idx+a] = st.Pos[3*last+a]
			st.Vel[3*idx+a] = st.Vel[3*last+a]
			if len(st.CoherencePosition) == 3*st.N {
				st.CoherencePosition[3*idx+a] = st.CoherencePosition[3*last+a]
			}
			if len(st.PilotVel) == 3*st.N {
				st.PilotVel[3*idx+a] = st.PilotVel[3*last+a]
			}
		}
	}
	st.N = last
	st.Bytes = st.Bytes[:last]
	st.Seqs = st.Seqs[:last]
	st.TokenIDs = st.TokenIDs[:last]
	st.ContentIDs = st.ContentIDs[:last]
	st.Phase = st.Phase[:last]
	st.Omega = st.Omega[:last]
	st.Energy = st.Energy[:last]
	st.Mass = st.Mass[:last]
	st.Heat = st.Heat[:last]
	if len(st.MaterialEnergy) > last {
		st.MaterialEnergy = st.MaterialEnergy[:last]
	}
	st.Amp = st.Amp[:last]
	if len(st.PhasePotential) > last {
		st.PhasePotential = st.PhasePotential[:last]
	}
	st.Clamped = st.Clamped[:last]
	st.Dark = st.Dark[:last]
	st.Pos = st.Pos[:3*last]
	st.Vel = st.Vel[:3*last]
	if len(st.CoherencePosition) >= 3*last {
		st.CoherencePosition = st.CoherencePosition[:3*last]
	}
	if len(st.PilotVel) >= 3*last {
		st.PilotVel = st.PilotVel[:3*last]
	}
}

func (m *ClusterManifold) partitionAndUploadLocked(ctx context.Context) error {
	if !m.dirtyParticles {
		return nil
	}
	buckets := make([]*sensorium.State, len(m.ranks))
	for r := range buckets {
		buckets[r] = m.newEmptyState(0)
	}
	for i := range m.state.N {
		owner := m.part.OwnerOf(m.plan, m.state.Pos[3*i], m.spacing)
		m.appendStateRow(buckets[owner], m.state, i)
	}
	err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.LoadParticles(ctx, func(p proto.Worker_loadParticles_Params) error {
			ps, err := p.NewState()
			if err != nil {
				return err
			}
			return m.codec.EncodeState(ps, buckets[r])
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return err
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	})
	if err == nil {
		m.dirtyParticles = false
	}
	return err
}

func (m *ClusterManifold) collectStatesLocked(ctx context.Context) (*sensorium.State, error) {
	perRank := make([]*sensorium.State, len(m.ranks))
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.StoreParticles(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return err
		}
		se, _ := res.Err()
		if dErr := m.codec.DecodeError(se); dErr != nil {
			return dErr
		}
		ps, err := res.State()
		if err != nil {
			return err
		}
		perRank[r] = m.codec.DecodeState(ps)
		return nil
	}); err != nil {
		return nil, err
	}
	total := 0
	for _, st := range perRank {
		if st != nil {
			total += st.N
		}
	}
	merged := m.newEmptyState(total)
	for _, st := range perRank {
		if st == nil {
			continue
		}
		for i := range st.N {
			m.appendStateRow(merged, st, i)
		}
	}
	return merged, nil
}

func (m *ClusterManifold) checkpointAll(ctx context.Context, op proto.CheckpointOp, slot int32) error {
	return m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.Checkpoint(ctx, func(p proto.Worker_checkpoint_Params) error {
			p.SetOp(op)
			p.SetSlot(slot)
			return nil
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return err
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	})
}

func (m *ClusterManifold) exchangeHaloAll(ctx context.Context, kind proto.HaloKind) ([]float64, error) {
	tag := m.nextTag()
	energies := make([]float64, len(m.ranks))
	err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.ExchangeHalo(ctx, func(p proto.Worker_exchangeHalo_Params) error {
			p.SetKind(kind)
			p.SetTag(tag)
			return nil
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return err
		}
		se, _ := res.Err()
		if dErr := m.codec.DecodeError(se); dErr != nil {
			return dErr
		}
		energies[r] = res.InteriorEnergy()
		return nil
	})
	return energies, err
}

func (m *ClusterManifold) migrateAll(ctx context.Context) error {
	if len(m.ranks) <= 1 {
		return nil
	}
	tag := m.nextTag()
	return m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.MigrateParticles(ctx, func(p proto.Worker_migrateParticles_Params) error {
			p.SetTag(tag)
			return nil
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return err
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	})
}

func (m *ClusterManifold) gatherMatterTotals(ctx context.Context) (totalMatter, oscEnergy float64, err error) {
	osc := make([]float64, len(m.ranks))
	mat := make([]float64, len(m.ranks))
	err = m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.ParticleTotals(ctx, nil)
		defer rel()
		res, pErr := fut.Struct()
		if pErr != nil {
			return pErr
		}
		osc[r] = res.Osc()
		mat[r] = res.MaterialTotal()
		return nil
	})
	for r := range m.ranks {
		oscEnergy += osc[r]
		totalMatter += mat[r] + osc[r]
	}
	return totalMatter, oscEnergy, err
}

func (m *ClusterManifold) depositAndStability(ctx context.Context, bookResidual bool) (bound float64, beforeEnergies []float64, err error) {
	depMat := make([]float64, len(m.ranks))
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.DepositMaterial(ctx, nil)
		defer rel()
		res, dErr := fut.Struct()
		if dErr != nil {
			return dErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		sum, _ := res.Summary()
		depMat[r] = sum.MaterialTotal()
		return nil
	}); err != nil {
		return 0, nil, err
	}
	beforeEnergies, err = m.exchangeHaloAll(ctx, proto.HaloKind_depositRightGhost)
	if err != nil {
		return 0, nil, err
	}
	if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_hydro); err != nil {
		return 0, nil, err
	}
	globalDep := 0.0
	globalMat := 0.0
	for r := range m.ranks {
		globalDep += beforeEnergies[r]
		globalMat += depMat[r]
	}

	stabs := make([]sensorium.StabilitySummary, len(m.ranks))
	err = m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.FinalizeDepositResidual(ctx, func(p proto.Worker_finalizeDepositResidual_Params) error {
			p.SetGlobalDeposited(globalDep)
			p.SetGlobalMaterial(globalMat)
			p.SetIsPrimary(r == 0 && bookResidual)
			return nil
		})
		defer rel()
		res, fErr := fut.Struct()
		if fErr != nil {
			return fErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		beforeEnergies[r] = res.DepositedInterior()
		ss, _ := res.Summary()
		stabs[r] = sensorium.StabilitySummary{
			MaxRate:        ss.MaxRate(),
			HyperbolicRate: ss.HyperbolicRate(),
			ViscousRate:    ss.ViscousRate(),
			ThermalRate:    ss.ThermalRate(),
			MaxSpeed:       ss.MaxSpeed(),
			MaxPhaseRate:   ss.MaxPhaseRate(),
			ContactDT:      ss.ContactDT(),
			ContactElastic: ss.ContactElastic(),
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}

	if m.controls.Contacts.Enabled {
		if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_contactGhosts); err != nil {
			return 0, nil, err
		}
		err = m.forEachRank(ctx, func(r int, rc rankClient) error {
			fut, rel := rc.worker.ContactKick(ctx, func(p proto.Worker_contactKick_Params) error {
				p.SetDt(float32(m.controls.MaxStep))
				p.SetRatesOnly(true)
				return nil
			})
			defer rel()
			res, cErr := fut.Struct()
			if cErr != nil {
				return cErr
			}
			se, _ := res.Err()
			if decErr := m.codec.DecodeError(se); decErr != nil {
				return decErr
			}
			cs, _ := res.Summary()
			stabs[r].ContactDT = cs.LimitedDT()
			stabs[r].ContactElastic = cs.ElasticEnergy()
			return nil
		})
		if err != nil {
			return 0, nil, err
		}
	}

	mergedStab := m.coll.MergeStability(stabs)
	bounds := make([]float64, len(m.ranks))
	err = m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.ApplyStabilityLimits(ctx, func(p proto.Worker_applyStabilityLimits_Params) error {
			gp, gErr := p.NewGlobal()
			if gErr != nil {
				return gErr
			}
			gp.SetMaxRate(mergedStab.MaxRate)
			gp.SetHyperbolicRate(mergedStab.HyperbolicRate)
			gp.SetViscousRate(mergedStab.ViscousRate)
			gp.SetThermalRate(mergedStab.ThermalRate)
			gp.SetMaxSpeed(mergedStab.MaxSpeed)
			gp.SetMaxPhaseRate(mergedStab.MaxPhaseRate)
			gp.SetContactDT(mergedStab.ContactDT)
			gp.SetContactElastic(mergedStab.ContactElastic)
			return nil
		})
		defer rel()
		res, aErr := fut.Struct()
		if aErr != nil {
			return aErr
		}
		bounds[r] = res.Bound()
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return bounds[0], beforeEnergies, nil
}

func (m *ClusterManifold) solvePoisson(ctx context.Context, dt float32, checkDisplacement bool) (fieldEnergy float64, err error) {
	nr := len(m.ranks)
	slabSpectra := make([][]float32, nr)
	err = m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.PoissonInitForwardYZ(ctx, func(p proto.Worker_poissonInitForwardYZ_Params) error {
			p.SetGravityG(float32(m.controls.GravityG))
			return nil
		})
		defer rel()
		res, pErr := fut.Struct()
		if pErr != nil {
			return pErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		raw, _ := res.YzSpectrum()
		slabSpectra[r] = m.codec.BytesToFloat32s(raw)
		return nil
	})
	if err != nil {
		return 0, err
	}

	pencilsIn := m.coll.TransposeSlabsToPencils(m.plan, slabSpectra)
	pencilsOut := make([][]float32, nr)
	err = m.forEachRank(ctx, func(r int, rc rankClient) error {
		inBytes := m.codec.Float32sToBytes(pencilsIn[r])
		fut, rel := rc.worker.PoissonPencilPass(ctx, func(p proto.Worker_poissonPencilPass_Params) error {
			return p.SetPencils(inBytes)
		})
		defer rel()
		res, pErr := fut.Struct()
		if pErr != nil {
			return pErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		raw, _ := res.PencilsOut()
		pencilsOut[r] = m.codec.BytesToFloat32s(raw)
		return nil
	})
	if err != nil {
		return 0, err
	}

	solvedSlabs := m.coll.TransposePencilsToSlabs(m.plan, pencilsOut)
	err = m.forEachRank(ctx, func(r int, rc rankClient) error {
		slabBytes := m.codec.Float32sToBytes(solvedSlabs[r])
		fut, rel := rc.worker.PoissonBackwardExport(ctx, func(p proto.Worker_poissonBackwardExport_Params) error {
			return p.SetTransposed(slabBytes)
		})
		defer rel()
		res, pErr := fut.Struct()
		if pErr != nil {
			return pErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	})
	if err != nil {
		return 0, err
	}

	if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_phi); err != nil {
		return 0, err
	}

	fe := make([]float64, nr)
	accels := make([]float64, nr)
	err = m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.PoissonGradStats(ctx, func(p proto.Worker_poissonGradStats_Params) error {
			p.SetDt(dt)
			return nil
		})
		defer rel()
		res, pErr := fut.Struct()
		if pErr != nil {
			return pErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		gs, _ := res.Gravity()
		fe[r] = gs.FieldEnergy()
		accels[r] = gs.MaxAccel()
		return nil
	})
	if err != nil {
		return 0, err
	}
	maxAccel := 0.0
	for r := range nr {
		fieldEnergy += fe[r]
		maxAccel = math.Max(maxAccel, accels[r])
	}
	if checkDisplacement && 0.5*maxAccel*float64(2*dt)*float64(2*dt) > m.controls.ParticleCells*m.spacing {
		return 0, &sensorium.CoupledStepError{
			Operator: "gravity displacement",
			Index:    -1,
			Retry:    true,
			Detail:   "gravity kick exceeds cell displacement criterion",
		}
	}
	return fieldEnergy, nil
}

func (m *ClusterManifold) distributedRemap(ctx context.Context, dt float32, fieldAfter float64) error {
	nr := len(m.ranks)
	rankPos := make([][]float32, nr)
	rankMass := make([][]float32, nr)
	cellStats := make([]sensorium.RemapCellSummary, nr)

	err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.GatherDual(ctx, func(p proto.Worker_gatherDual_Params) error {
			p.SetDt(dt)
			return nil
		})
		defer rel()
		res, gErr := fut.Struct()
		if gErr != nil {
			return gErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		posRaw, _ := res.GatheredPos()
		massRaw, _ := res.GatheredMass()
		rankPos[r] = m.codec.BytesToFloat32s(posRaw)
		rankMass[r] = m.codec.BytesToFloat32s(massRaw)
		st, _ := res.Stats()
		cellStats[r].ActiveCount = int(st.ActiveCount())
		cellStats[r].CellsMass = st.CellsMass()
		cellStats[r].GridEnergy = st.GridEnergy()
		if gm, gErr := st.GridMomentum(); gErr == nil && gm.Len() == 3 {
			for a := range 3 {
				cellStats[r].GridMomentum[a] = gm.At(a)
			}
		}
		if am, aErr := st.AbsGridMomentum(); aErr == nil && am.Len() == 3 {
			for a := range 3 {
				cellStats[r].AbsGridMomentum[a] = am.At(a)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	var globalStats sensorium.RemapCellSummary
	counts := make([]int, nr)
	offsets := make([]int, nr+1)
	for r := range nr {
		globalStats.ActiveCount += cellStats[r].ActiveCount
		globalStats.CellsMass += cellStats[r].CellsMass
		globalStats.GridEnergy += cellStats[r].GridEnergy
		for a := range 3 {
			globalStats.GridMomentum[a] += cellStats[r].GridMomentum[a]
			globalStats.AbsGridMomentum[a] += cellStats[r].AbsGridMomentum[a]
		}
		counts[r] = len(rankMass[r])
		offsets[r+1] = offsets[r] + counts[r]
	}
	np := offsets[nr]
	posGlobal := make([]float32, 0, 3*np)
	massGlobal := make([]float32, 0, np)
	particlesMass := 0.0
	for r := range nr {
		posGlobal = append(posGlobal, rankPos[r]...)
		massGlobal = append(massGlobal, rankMass[r]...)
		for _, mp := range rankMass[r] {
			if !(mp > 0) || math.IsNaN(float64(mp)) || math.IsInf(float64(mp), 0) {
				return &sensorium.CoupledStepError{Operator: "RemapConservative", Index: -1, Retry: false, Detail: "invalid particle mass"}
			}
			particlesMass += float64(mp)
		}
	}

	tol := m.controls.RemapTolerance
	if !(globalStats.CellsMass > 0) || math.Abs(globalStats.CellsMass-particlesMass) > tol*particlesMass {
		return &sensorium.CoupledStepError{Operator: "RemapConservative", Index: -1, Retry: false, Detail: "grid/particle mass mismatch"}
	}
	massScale := float32(particlesMass / globalStats.CellsMass)
	massRoundoff := float64(massScale) - 1
	width := float32(m.controls.RemapWidthCells)
	posBytes := m.codec.Float32sToBytes(posGlobal)

	var mix AndersonMix
	var compZero CompReal
	start := make([]float64, np)
	safeCols := make([]float64, np)
	var colsGlobal, lsGlobal, refVel []float32
	var worst float64
	var itersDone int
	history, accelerated := false, false
	safeResidual := 0.0
	converged := false

	for it := 0; it < m.controls.RemapIterations; it++ {
		reset := it == 0
		colsBytes := m.codec.Float32sToBytes(colsGlobal)
		if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
			fut, rel := rc.worker.RemapRowStep(ctx, func(p proto.Worker_remapRowStep_Params) error {
				if err := p.SetPosGlobal(posBytes); err != nil {
					return err
				}
				if err := p.SetColsGlobal(colsBytes); err != nil {
					return err
				}
				p.SetWidth(width)
				p.SetMassScale(massScale)
				p.SetResetCols(reset)
				return nil
			})
			defer rel()
			res, rErr := fut.Struct()
			if rErr != nil {
				return rErr
			}
			se, _ := res.Err()
			return m.codec.DecodeError(se)
		}); err != nil {
			return err
		}

		partials := make([][]float32, nr)
		peakVels := make([][]float32, nr)
		if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
			fut, rel := rc.worker.RemapColPartial(ctx, func(p proto.Worker_remapColPartial_Params) error {
				if err := p.SetPosGlobal(posBytes); err != nil {
					return err
				}
				p.SetWidth(width)
				p.SetMassScale(massScale)
				return nil
			})
			defer rel()
			res, rErr := fut.Struct()
			if rErr != nil {
				return rErr
			}
			se, _ := res.Err()
			if decErr := m.codec.DecodeError(se); decErr != nil {
				return decErr
			}
			pRaw, _ := res.Partial()
			vRaw, _ := res.PeakVel()
			partials[r] = m.codec.BytesToFloat32s(pRaw)
			peakVels[r] = m.codec.BytesToFloat32s(vRaw)
			return nil
		}); err != nil {
			return err
		}

		lsGlobal, refVel, colsGlobal, err = m.coll.MergeColPartials(np, partials, peakVels, massGlobal)
		if err != nil {
			return err
		}

		if (it+1)%8 == 0 || it+1 == m.controls.RemapIterations {
			resColsBytes := m.codec.Float32sToBytes(colsGlobal)
			worsts := make([]float64, nr)
			if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
				fut, rel := rc.worker.RemapResidual(ctx, func(p proto.Worker_remapResidual_Params) error {
					if err := p.SetColsGlobal(resColsBytes); err != nil {
						return err
					}
					p.SetNp(int32(np))
					p.SetWidth(width)
					p.SetMassScale(massScale)
					return nil
				})
				defer rel()
				res, rErr := fut.Struct()
				if rErr != nil {
					return rErr
				}
				se, _ := res.Err()
				if decErr := m.codec.DecodeError(se); decErr != nil {
					return decErr
				}
				worsts[r] = float64(res.Worst())
				return nil
			}); err != nil {
				return err
			}
			worst = 0
			for _, w := range worsts {
				if w > worst {
					worst = w
				}
			}
			itersDone = it + 1
			if worst <= tol {
				converged = true
				break
			}
			if accelerated && worst >= safeResidual {
				for i := range np {
					cr := compZero.FromFloat64(safeCols[i])
					colsGlobal[2*i] = cr.Hi
					colsGlobal[2*i+1] = cr.Lo
					start[i] = safeCols[i]
				}
				accelerated = false
				history = false
				mix.Clear()
				continue
			}
			mean := 0.0
			for i := range np {
				mean += float64(colsGlobal[2*i]) + float64(colsGlobal[2*i+1])
			}
			mean /= float64(np)
			output := make([]float64, np)
			delta := make([]float64, np)
			for i := range np {
				output[i] = (float64(colsGlobal[2*i]) + float64(colsGlobal[2*i+1])) - mean
				delta[i] = output[i] - start[i]
				safeCols[i] = output[i]
			}
			proposal := mix.Propose(output, delta)
			propose := history
			for _, v := range proposal {
				if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > math.MaxFloat32 {
					propose = false
					break
				}
			}
			for i := range np {
				if propose {
					start[i] = proposal[i]
				} else {
					start[i] = safeCols[i]
				}
				cr := compZero.FromFloat64(start[i])
				colsGlobal[2*i] = cr.Hi
				colsGlobal[2*i+1] = cr.Lo
			}
			history = true
			accelerated = propose
			safeResidual = worst
		}
	}

	if !converged {
		return &sensorium.CoupledStepError{
			Operator: "RemapConservative",
			Index:    -1,
			Retry:    true,
			Detail:   fmt.Sprintf("Sinkhorn failed to converge: worst=%g > tol=%g", worst, tol),
		}
	}

	gravity := m.controls.GravityG > 0
	var oldU, newU float64
	var atParticleGlobal []float32
	if gravity {
		oldU = fieldAfter
		if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
			fut, rel := rc.worker.PrepareRemapGravity(ctx, nil)
			defer rel()
			res, gErr := fut.Struct()
			if gErr != nil {
				return gErr
			}
			se, _ := res.Err()
			return m.codec.DecodeError(se)
		}); err != nil {
			return err
		}
		if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_depositBothGhosts); err != nil {
			return err
		}
		newU, err = m.solvePoisson(ctx, dt, false)
		if err != nil {
			return err
		}
		if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
			fut, rel := rc.worker.RestoreHydroAfterRemapGravity(ctx, nil)
			defer rel()
			res, rErr := fut.Struct()
			if rErr != nil {
				return rErr
			}
			se, _ := res.Err()
			return m.codec.DecodeError(se)
		}); err != nil {
			return err
		}

		phiRank := make([][]float32, nr)
		if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
			fut, rel := rc.worker.GravityRemapPhiSample(ctx, nil)
			defer rel()
			res, sErr := fut.Struct()
			if sErr != nil {
				return sErr
			}
			se, _ := res.Err()
			if decErr := m.codec.DecodeError(se); decErr != nil {
				return decErr
			}
			raw, _ := res.AtParticle()
			phiRank[r] = m.codec.BytesToFloat32s(raw)
			return nil
		}); err != nil {
			return err
		}
		atParticleGlobal = make([]float32, 0, np)
		for _, pr := range phiRank {
			atParticleGlobal = append(atParticleGlobal, pr...)
		}
	}

	lsBytes := m.codec.Float32sToBytes(lsGlobal)
	rvBytes := m.codec.Float32sToBytes(refVel)
	mom1 := make([][]float32, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.RemapMoments1(ctx, func(p proto.Worker_remapMoments1_Params) error {
			if err := p.SetLsGlobal(lsBytes); err != nil {
				return err
			}
			if err := p.SetRefVel(rvBytes); err != nil {
				return err
			}
			p.SetWidth(width)
			p.SetMassScale(massScale)
			return nil
		})
		defer rel()
		res, mErr := fut.Struct()
		if mErr != nil {
			return mErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		raw, _ := res.Moments()
		mom1[r] = m.codec.BytesToFloat32s(raw)
		return nil
	}); err != nil {
		return err
	}

	deltaVel := make([]float32, 3*np)
	for p := range np {
		var d0, d1, d2 float64
		for r := range nr {
			if len(mom1[r]) >= 5*(p+1) {
				d0 += float64(mom1[r][5*p])
				d1 += float64(mom1[r][5*p+1])
				d2 += float64(mom1[r][5*p+2])
			}
		}
		deltaVel[3*p] = float32(d0)
		deltaVel[3*p+1] = float32(d1)
		deltaVel[3*p+2] = float32(d2)
	}
	dvBytes := m.codec.Float32sToBytes(deltaVel)
	apBytes := m.codec.Float32sToBytes(atParticleGlobal)
	mom2 := make([][]float32, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.RemapMoments2(ctx, func(p proto.Worker_remapMoments2_Params) error {
			if err := p.SetLsGlobal(lsBytes); err != nil {
				return err
			}
			if err := p.SetRefVel(rvBytes); err != nil {
				return err
			}
			if err := p.SetDeltaVel(dvBytes); err != nil {
				return err
			}
			if err := p.SetAtParticle(apBytes); err != nil {
				return err
			}
			p.SetWidth(width)
			p.SetMassScale(massScale)
			p.SetGravity(gravity)
			return nil
		})
		defer rel()
		res, mErr := fut.Struct()
		if mErr != nil {
			return mErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		raw, _ := res.VarWork()
		mom2[r] = m.codec.BytesToFloat32s(raw)
		return nil
	}); err != nil {
		return err
	}

	velGlobal, heatGlobal, totalGlobal, gravGlobal, summary, err := m.coll.AssembleRemapOutputs(
		massGlobal, refVel, mom1, mom2, gravity, globalStats, tol,
		oldU, newU, worst, itersDone, massRoundoff, m.controls.RemapWidthCells,
	)
	if err != nil {
		return err
	}

	return m.forEachRank(ctx, func(r int, rc rankClient) error {
		b, e := offsets[r], offsets[r+1]
		velB := m.codec.Float32sToBytes(velGlobal[3*b : 3*e])
		heatB := m.codec.Float32sToBytes(heatGlobal[b:e])
		totB := m.codec.Float32sToBytes(totalGlobal[b:e])
		gwB := m.codec.Float32sToBytes(gravGlobal[b:e])
		fut, rel := rc.worker.RemapCommit(ctx, func(p proto.Worker_remapCommit_Params) error {
			if err := p.SetVelLocal(velB); err != nil {
				return err
			}
			if err := p.SetHeatLocal(heatB); err != nil {
				return err
			}
			if err := p.SetTotalLocal(totB); err != nil {
				return err
			}
			if err := p.SetGravWorkLocal(gwB); err != nil {
				return err
			}
			sp, sErr := p.NewSummary()
			if sErr != nil {
				return sErr
			}
			sp.SetMaxMarginalResidual(summary.MaxMarginalResidual)
			sp.SetIterations(int32(summary.Iterations))
			sp.SetMassRoundoffScale(summary.MassRoundoffScale)
			sp.SetMixingTotal(summary.MixingTotal)
			sp.SetEnergyResidual(summary.EnergyResidual)
			mr, mErr := sp.NewMomentumResidual(3)
			if mErr != nil {
				return mErr
			}
			for a := range 3 {
				mr.Set(a, summary.MomentumResidual[a])
			}
			sp.SetWidthCells(summary.WidthCells)
			sp.SetGravityFieldEnergy(summary.GravityFieldEnergy)
			sp.SetGravityRemapWork(summary.GravityRemapWork)
			sp.SetGravityRemapError(summary.GravityRemapError)
			p.SetIsPrimary(r == 0)
			return nil
		})
		defer rel()
		res, cErr := fut.Struct()
		if cErr != nil {
			return cErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	})
}

func (m *ClusterManifold) attemptSubstep(ctx context.Context, dt float32, beforeEnergies []float64) (float64, []sensorium.SlabHealthSummary, error) {
	nr := len(m.ranks)
	if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.SetStepDeltaT(ctx, func(p proto.Worker_setStepDeltaT_Params) error {
			p.SetDt(dt)
			p.SetPhysicalTime(m.physicalTime)
			return nil
		})
		defer rel()
		res, sErr := fut.Struct()
		if sErr != nil {
			return sErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		return 0, nil, err
	}

	if m.controls.Contacts.Enabled {
		if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_contactGhosts); err != nil {
			return 0, nil, err
		}
		if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
			fut, rel := rc.worker.ContactKick(ctx, func(p proto.Worker_contactKick_Params) error {
				p.SetDt(0.5 * dt)
				p.SetRatesOnly(false)
				return nil
			})
			defer rel()
			res, cErr := fut.Struct()
			if cErr != nil {
				return cErr
			}
			se, _ := res.Err()
			return m.codec.DecodeError(se)
		}); err != nil {
			return 0, nil, err
		}
		var depErr error
		_, beforeEnergies, depErr = m.depositAndStability(ctx, true)
		if depErr != nil {
			return 0, nil, depErr
		}
	}

	var fieldBefore, fieldAfter float64
	localKickDelta := make([]float64, nr)
	globalKickDelta := 0.0
	if m.controls.GravityG > 0 {
		var err error
		fieldBefore, err = m.solvePoisson(ctx, 0.5*dt, true)
		if err != nil {
			return 0, nil, err
		}
		if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
			fut, rel := rc.worker.GravityKick(ctx, func(p proto.Worker_gravityKick_Params) error {
				p.SetDt(0.5 * dt)
				p.SetStage(0)
				p.SetGlobalFieldEnergy(fieldBefore)
				p.SetSaveStage(true)
				p.SetIsPrimary(r == 0)
				return nil
			})
			defer rel()
			res, kErr := fut.Struct()
			if kErr != nil {
				return kErr
			}
			se, _ := res.Err()
			if decErr := m.codec.DecodeError(se); decErr != nil {
				return decErr
			}
			localKickDelta[r] += res.WorkDelta()
			return nil
		}); err != nil {
			return 0, nil, err
		}
		if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_hydro); err != nil {
			return 0, nil, err
		}
	}

	if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.HydroStage1(ctx, func(p proto.Worker_hydroStage1_Params) error {
			p.SetDt(dt)
			return nil
		})
		defer rel()
		res, hErr := fut.Struct()
		if hErr != nil {
			return hErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		return 0, nil, err
	}
	if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_hydroWork1); err != nil {
		return 0, nil, err
	}

	if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.HydroStage2Budget(ctx, func(p proto.Worker_hydroStage2Budget_Params) error {
			p.SetDt(dt)
			return nil
		})
		defer rel()
		res, hErr := fut.Struct()
		if hErr != nil {
			return hErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		return 0, nil, err
	}

	if m.controls.GravityG > 0 {
		var err error
		fieldAfter, err = m.solvePoisson(ctx, 0.5*dt, true)
		if err != nil {
			return 0, nil, err
		}
		if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
			fut, rel := rc.worker.GravityKick(ctx, func(p proto.Worker_gravityKick_Params) error {
				p.SetDt(0.5 * dt)
				p.SetStage(1)
				p.SetGlobalFieldEnergy(fieldAfter)
				p.SetSaveStage(false)
				p.SetIsPrimary(r == 0)
				return nil
			})
			defer rel()
			res, kErr := fut.Struct()
			if kErr != nil {
				return kErr
			}
			se, _ := res.Err()
			if decErr := m.codec.DecodeError(se); decErr != nil {
				return decErr
			}
			localKickDelta[r] += res.WorkDelta()
			return nil
		}); err != nil {
			return 0, nil, err
		}
		if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_hydro); err != nil {
			return 0, nil, err
		}
		if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_phiPrior); err != nil {
			return 0, nil, err
		}
		if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_fluxBase); err != nil {
			return 0, nil, err
		}
	}

	compatWorks := make([]float64, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.GravityCompatibleFinalize(ctx, func(p proto.Worker_gravityCompatibleFinalize_Params) error {
			p.SetDt(dt)
			p.SetBeforeEnergy(beforeEnergies[r])
			p.SetGravityWorkDelta(localKickDelta[r])
			p.SetFieldBefore(fieldBefore)
			p.SetFieldAfter(fieldAfter)
			p.SetIsPrimary(r == 0)
			return nil
		})
		defer rel()
		res, fErr := fut.Struct()
		if fErr != nil {
			return fErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		compatWorks[r] = res.CompatWork()
		return nil
	}); err != nil {
		return 0, nil, err
	}

	var gravityBalanceDelta float64
	if m.controls.GravityG > 0 {
		globalCompat := 0.0
		for r := range nr {
			globalKickDelta += localKickDelta[r]
			globalCompat += compatWorks[r]
		}
		gravityBalanceDelta = globalKickDelta + globalCompat + fieldAfter - fieldBefore
	}

	if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_hydro); err != nil {
		return 0, nil, err
	}
	if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.ExportDual(ctx, nil)
		defer rel()
		res, eErr := fut.Struct()
		if eErr != nil {
			return eErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		return 0, nil, err
	}

	if err := m.distributedRemap(ctx, dt, fieldAfter); err != nil {
		return 0, nil, err
	}

	if err := m.migrateAll(ctx); err != nil {
		return 0, nil, err
	}

	if m.controls.Contacts.Enabled {
		if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_contactGhosts); err != nil {
			return 0, nil, err
		}
		if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
			fut, rel := rc.worker.ContactKick(ctx, func(p proto.Worker_contactKick_Params) error {
				p.SetDt(0.5 * dt)
				p.SetRatesOnly(false)
				return nil
			})
			defer rel()
			res, cErr := fut.Struct()
			if cErr != nil {
				return cErr
			}
			se, _ := res.Err()
			return m.codec.DecodeError(se)
		}); err != nil {
			return 0, nil, err
		}
	}

	tempSums := make([]float64, nr)
	massSums := make([]float64, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.PlanckExchange(ctx, func(p proto.Worker_planckExchange_Params) error {
			p.SetDt(dt)
			return nil
		})
		defer rel()
		res, pErr := fut.Struct()
		if pErr != nil {
			return pErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		tempSums[r] = res.BathTempSum()
		massSums[r] = res.BathMassSum()
		return nil
	}); err != nil {
		return 0, nil, err
	}

	var totTemp, totMass float64
	for r := range nr {
		totTemp += tempSums[r]
		totMass += massSums[r]
	}
	totParts := m.state.N
	sigmaUsed, sigmaRaw, sigmaUniform, err := m.coll.ThermalSigma(totParts, totTemp, totMass, m.controls.Units, m.extent)
	if err != nil {
		return 0, nil, err
	}

	candPerRank := make([][]sensorium.AnchorCandidate, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.TopAnchorCandidates(ctx, nil)
		defer rel()
		res, cErr := fut.Struct()
		if cErr != nil {
			return cErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		list, _ := res.Candidates()
		out := make([]sensorium.AnchorCandidate, list.Len())
		for i := range list.Len() {
			item := list.At(i)
			posL, _ := item.Pos()
			cohL, _ := item.CohPos()
			out[i] = sensorium.AnchorCandidate{
				Mode:      int(item.Mode()),
				ContentID: item.ContentID(),
				Amp:       item.Amp(),
			}
			for a := range 3 {
				if posL.Len() > a {
					out[i].Pos[a] = posL.At(a)
				}
				if cohL.Len() > a {
					out[i].CohPos[a] = cohL.At(a)
				}
			}
		}
		candPerRank[r] = out
		return nil
	}); err != nil {
		return 0, nil, err
	}

	anchors := m.coll.MergeTopAnchors(m.maxModes, candPerRank)
	accumsPerRank := make([][]uint32, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.CoherenceAccumulate(ctx, func(p proto.Worker_coherenceAccumulate_Params) error {
			p.SetDt(dt)
			p.SetGlobalSigma(sigmaUsed)
			p.SetSigmaRaw(sigmaRaw)
			p.SetSigmaUsed(sigmaUsed)
			p.SetSigmaUniform(sigmaUniform)
			ap, aErr := p.NewAnchors()
			if aErr != nil {
				return aErr
			}
			return m.codec.EncodeGlobalAnchors(ap, anchors)
		})
		defer rel()
		res, aErr := fut.Struct()
		if aErr != nil {
			return aErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		raw, _ := res.Accums()
		accumsPerRank[r] = m.codec.BytesToUint32s(raw)
		return nil
	}); err != nil {
		return 0, nil, err
	}

	globalAccums := m.coll.MergeCoherenceAccums(accumsPerRank)
	accBytes := m.codec.Uint32sToBytes(globalAccums)
	localPots := make([][]float32, nr)
	localReacts := make([][]float32, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.CoherenceGPEReciprocal(ctx, func(p proto.Worker_coherenceGPEReciprocal_Params) error {
			p.SetDt(dt)
			if err := p.SetGlobalAccums(accBytes); err != nil {
				return err
			}
			p.SetGlobalSigma(sigmaUsed)
			p.SetRngSeed(m.rngSeed)
			ap, aErr := p.NewAnchors()
			if aErr != nil {
				return aErr
			}
			return m.codec.EncodeGlobalAnchors(ap, anchors)
		})
		defer rel()
		res, gErr := fut.Struct()
		if gErr != nil {
			return gErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		potRaw, _ := res.LocalPotential()
		reactRaw, _ := res.ReactionForce()
		localPots[r] = m.codec.BytesToFloat32s(potRaw)
		localReacts[r] = m.codec.BytesToFloat32s(reactRaw)
		return nil
	}); err != nil {
		return 0, nil, err
	}
	m.rngSeed += clusterSpectralHeads

	globalPot := make([]float32, m.maxModes)
	globalReact := make([]float32, 3*len(anchors.UniqueContentIDs))
	for r := range nr {
		for i := range min(len(localPots[r]), len(globalPot)) {
			globalPot[i] += localPots[r][i]
		}
		for i := range min(len(localReacts[r]), len(globalReact)) {
			globalReact[i] += localReacts[r][i]
		}
	}
	potBytes := m.codec.Float32sToBytes(globalPot)
	reactBytes := m.codec.Float32sToBytes(globalReact)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.CoherenceCommit(ctx, func(p proto.Worker_coherenceCommit_Params) error {
			p.SetDt(dt)
			if err := p.SetGlobalPot(potBytes); err != nil {
				return err
			}
			if err := p.SetGlobalReaction(reactBytes); err != nil {
				return err
			}
			p.SetGlobalSigma(sigmaUsed)
			p.SetIsPrimary(r == 0)
			ap, aErr := p.NewAnchors()
			if aErr != nil {
				return aErr
			}
			return m.codec.EncodeGlobalAnchors(ap, anchors)
		})
		defer rel()
		res, cErr := fut.Struct()
		if cErr != nil {
			return cErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		return 0, nil, err
	}

	if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.ProjectSpatialWave(ctx, func(p proto.Worker_projectSpatialWave_Params) error {
			p.SetGlobalParticles(int32(totParts))
			p.SetGlobalSigma(sigmaUsed)
			ap, aErr := p.NewAnchors()
			if aErr != nil {
				return aErr
			}
			return m.codec.EncodeGlobalAnchors(ap, anchors)
		})
		defer rel()
		res, pErr := fut.Struct()
		if pErr != nil {
			return pErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		return 0, nil, err
	}

	if _, err := m.exchangeHaloAll(ctx, proto.HaloKind_psi); err != nil {
		return 0, nil, err
	}

	pilotParts := make([]sensorium.PilotSummary, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.GatherPilotWave(ctx, func(p proto.Worker_gatherPilotWave_Params) error {
			p.SetDt(dt)
			return nil
		})
		defer rel()
		res, gErr := fut.Struct()
		if gErr != nil {
			return gErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		ps, _ := res.Summary()
		densRaw, _ := ps.Densities()
		pilotParts[r] = sensorium.PilotSummary{
			PilotWork: ps.PilotWork(),
			Densities: m.codec.BytesToFloat64s(densRaw),
			Speed2Sum: ps.Speed2Sum(),
			Disp2Sum:  ps.Disp2Sum(),
			MaxErr:    ps.MaxErr(),
			MaxSpeed:  ps.MaxSpeed(),
			MaxDisp:   ps.MaxDisp(),
		}
		return nil
	}); err != nil {
		return 0, nil, err
	}

	pilotHealth := m.coll.MergePilotHealth(pilotParts)
	if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.ApplyPilotHealth(ctx, func(p proto.Worker_applyPilotHealth_Params) error {
			pp, pErr := p.NewPilot()
			if pErr != nil {
				return pErr
			}
			pp.SetDensityP01(pilotHealth.DensityP01)
			pp.SetDensityP10(pilotHealth.DensityP10)
			pp.SetDensityMedian(pilotHealth.DensityMedian)
			pp.SetIntegrationErrorMax(pilotHealth.IntegrationErrorMax)
			pp.SetSpeedRMS(pilotHealth.SpeedRMS)
			pp.SetSpeedMax(pilotHealth.SpeedMax)
			pp.SetDisplacementRMS(pilotHealth.DisplacementRMS)
			pp.SetDisplacementMax(pilotHealth.DisplacementMax)
			pp.SetMinDensity(pilotHealth.MinDensity)
			return nil
		})
		defer rel()
		res, aErr := fut.Struct()
		if aErr != nil {
			return aErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		return 0, nil, err
	}

	if err := m.migrateAll(ctx); err != nil {
		return 0, nil, err
	}

	summaries := make([]sensorium.SlabHealthSummary, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.MeasureHealthObserve(ctx, nil)
		defer rel()
		res, mErr := fut.Struct()
		if mErr != nil {
			return mErr
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		hs, _ := res.Summary()
		decoded, dErr := m.codec.DecodeHealthSummary(hs)
		if dErr != nil {
			return dErr
		}
		summaries[r] = decoded
		return nil
	}); err != nil {
		return 0, nil, err
	}

	return gravityBalanceDelta, summaries, nil
}

/*
Step merges an optional incoming particle batch and synchronously advances all
remote GPU slabs across one stability-limited coupled macro interval.
*/
func (m *ClusterManifold) Step(incoming *sensorium.State) (*sensorium.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.ranks) == 0 {
		return nil, fmt.Errorf("cluster: manifold not opened")
	}
	if incoming != nil {
		m.mergeLocked(incoming)
	}
	if m.state == nil || m.state.N == 0 {
		return nil, fmt.Errorf("cluster: no global or local state provided")
	}

	ctx, cancel := m.context()
	defer cancel()

	if err := m.partitionAndUploadLocked(ctx); err != nil {
		return nil, err
	}

	m.macroSeed = m.rngSeed
	if err := m.checkpointAll(ctx, proto.CheckpointOp_capture, 0); err != nil {
		return nil, err
	}

	rollbackMacro := func() {
		rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer rCancel()
		_ = m.checkpointAll(rCtx, proto.CheckpointOp_restore, 0)
		m.rngSeed = m.macroSeed
	}

	initialMatter, _, err := m.gatherMatterTotals(ctx)
	if err != nil {
		rollbackMacro()
		return nil, err
	}
	injected := initialMatter
	if m.hasLastParticleEnergy {
		injected -= m.lastParticleEnergy
	}
	priorGravity := m.health.Sources.GravityFieldEnergy

	if err := m.forEachRank(ctx, func(_ int, rc rankClient) error {
		fut, rel := rc.worker.BeginMacroHealth(ctx, func(p proto.Worker_beginMacroHealth_Params) error {
			p.SetPriorGravityField(priorGravity)
			p.SetExogenous(injected)
			return nil
		})
		defer rel()
		res, bErr := fut.Struct()
		if bErr != nil {
			return bErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		rollbackMacro()
		return nil, err
	}

	bound, beforeEnergies, err := m.depositAndStability(ctx, !m.controls.Contacts.Enabled)
	if err != nil {
		rollbackMacro()
		return nil, err
	}

	request := m.defaultDT
	interval := float32(math.Min(request, bound))
	if float64(interval) > math.Min(request, bound) {
		interval = math.Nextafter32(interval, 0)
	}
	remaining := float64(interval)
	integ := sensorium.IntegratorHealth{RequestedDT: remaining, TargetDT: remaining}
	gravityBalanceResidual := 0.0
	var summaries []sensorium.SlabHealthSummary

	for remaining > 0 {
		if integ.Substeps >= m.controls.MaxSubsteps {
			rollbackMacro()
			return nil, fmt.Errorf("cluster: coupled integrator exceeded MaxSubsteps=%d", m.controls.MaxSubsteps)
		}
		if integ.Substeps > 0 {
			bound, beforeEnergies, err = m.depositAndStability(ctx, !m.controls.Contacts.Enabled)
			if err != nil {
				rollbackMacro()
				return nil, err
			}
		}
		dt := float32(math.Min(remaining, math.Min(m.controls.MaxStep, bound)))
		if float64(dt) > math.Min(remaining, math.Min(m.controls.MaxStep, bound)) {
			dt = math.Nextafter32(dt, 0)
		}

		m.substepSeed = m.rngSeed
		if err := m.checkpointAll(ctx, proto.CheckpointOp_capture, 1); err != nil {
			rollbackMacro()
			return nil, err
		}

		var gravDelta float64
		var stepSummaries []sensorium.SlabHealthSummary
		for retry := 0; ; retry++ {
			if dt <= 0 || float64(dt) > remaining || remaining-float64(dt) == remaining {
				rollbackMacro()
				return nil, fmt.Errorf("cluster: coupled timestep underflow dt=%g remaining=%g", dt, remaining)
			}
			gravDelta, stepSummaries, err = m.attemptSubstep(ctx, dt, beforeEnergies)
			if err == nil {
				break
			}
			_ = m.checkpointAll(ctx, proto.CheckpointOp_restore, 1)
			m.rngSeed = m.substepSeed

			if !m.isRetryableError(err) || retry >= m.controls.MaxRetries {
				rollbackMacro()
				return nil, err
			}
			integ.Rejections++
			dt *= 0.5
		}

		summaries = stepSummaries
		used := float64(dt)
		if integ.Substeps == 0 || used < integ.MinDT {
			integ.MinDT = used
		}
		integ.LastDT = used
		integ.AcceptedDT += used
		integ.Substeps++
		remaining -= used
		gravityBalanceResidual += gravDelta
	}

	finalMatter, _, err := m.gatherMatterTotals(ctx)
	if err != nil {
		rollbackMacro()
		return nil, err
	}

	globalCells := m.plan.GlobalX * m.plan.GlobalY * m.plan.GlobalZ
	primLimits := summaries[0].Health.Integrator
	integ.HyperbolicDT = primLimits.HyperbolicDT
	integ.ViscousDT = primLimits.ViscousDT
	integ.ThermalDT = primLimits.ThermalDT
	integ.ParticleDT = primLimits.ParticleDT
	integ.PhaseDT = primLimits.PhaseDT
	integ.CombinedDT = primLimits.CombinedDT
	integ.ContactDT = primLimits.ContactDT
	integ.Time = m.physicalTime + integ.AcceptedDT

	mergedHealth, mergedReading := m.coll.MergeHealthAndReading(summaries, 0, globalCells, m.maxModes, integ, 0, gravityBalanceResidual)
	ledger := &mergedHealth.Sources
	accounted := ledger.PICDepositEnergyResidual + ledger.GravityWork + ledger.GasEnergyResidual +
		ledger.PICRemapEnergy + ledger.PlanckRoundoff - ledger.CouplingHeatExport +
		ledger.PilotWork + ledger.CoherenceMechanicalWork + ledger.ContactMaterialWork + ledger.GravityRemapWork
	balanceResidual := finalMatter - initialMatter - accounted - ledger.MaterialRoundoff
	ledger.ParticleBalanceResidual = balanceResidual
	mergedReading.Health = mergedHealth

	if !mergedReading.IsFinite() {
		rollbackMacro()
		return nil, fmt.Errorf("cluster: nonfinite committed physical diagnostic")
	}

	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.FinalizeStep(ctx, func(p proto.Worker_finalizeStep_Params) error {
			p.SetAcceptedDT(integ.AcceptedDT)
			p.SetBalanceResidual(balanceResidual)
			p.SetIsPrimary(r == 0)
			ip, iErr := p.NewInteg()
			if iErr != nil {
				return iErr
			}
			ip.SetContactDT(integ.ContactDT)
			ip.SetRequestedDT(integ.RequestedDT)
			ip.SetTargetDT(integ.TargetDT)
			ip.SetAcceptedDT(integ.AcceptedDT)
			ip.SetLastDT(integ.LastDT)
			ip.SetMinDT(integ.MinDT)
			ip.SetTime(integ.Time)
			ip.SetHyperbolicDT(integ.HyperbolicDT)
			ip.SetViscousDT(integ.ViscousDT)
			ip.SetThermalDT(integ.ThermalDT)
			ip.SetParticleDT(integ.ParticleDT)
			ip.SetPhaseDT(integ.PhaseDT)
			ip.SetCombinedDT(integ.CombinedDT)
			ip.SetSubsteps(int32(integ.Substeps))
			ip.SetRejections(int32(integ.Rejections))
			return nil
		})
		defer rel()
		res, fErr := fut.Struct()
		if fErr != nil {
			return fErr
		}
		se, _ := res.Err()
		return m.codec.DecodeError(se)
	}); err != nil {
		rollbackMacro()
		return nil, err
	}

	outState, err := m.collectStatesLocked(ctx)
	if err != nil {
		rollbackMacro()
		return nil, err
	}

	m.physicalTime = integ.Time
	m.state = outState
	m.rebuildResidentIndexLocked()
	m.health = mergedHealth
	m.reading = mergedReading
	m.lastParticleEnergy = finalMatter
	m.hasLastParticleEnergy = true
	return m.state, nil
}

func (m *ClusterManifold) isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	type retryable interface {
		Unwrap() error
	}
	var target *sensorium.CoupledStepError
	cur := err
	for cur != nil {
		if ce, ok := cur.(*sensorium.CoupledStepError); ok {
			target = ce
			break
		}
		u, ok := cur.(retryable)
		if !ok {
			break
		}
		cur = u.Unwrap()
	}
	return target != nil && target.Retry
}

func (m *ClusterManifold) PackFields(momRho, energy, waveReal, waveImag []float32) (density, momentum, energyPeak, wave float32) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.ranks) == 0 {
		return 0, 0, 0, 0
	}
	ctx, cancel := m.context()
	defer cancel()

	gx := m.plan.GlobalX
	gy := m.plan.GlobalY
	nr := len(m.ranks)
	type slabOut struct {
		xBegin, nxLocal, ny, nz int
		mr, en, wr, wi          []float32
	}
	parts := make([]slabOut, nr)
	if err := m.forEachRank(ctx, func(r int, rc rankClient) error {
		fut, rel := rc.worker.PackFields(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return err
		}
		se, _ := res.Err()
		if decErr := m.codec.DecodeError(se); decErr != nil {
			return decErr
		}
		f, _ := res.Fields()
		mrRaw, _ := f.MomRho()
		enRaw, _ := f.Energy()
		wrRaw, _ := f.WaveReal()
		wiRaw, _ := f.WaveImag()
		parts[r] = slabOut{
			xBegin:  int(f.XBegin()),
			nxLocal: int(f.NxLocal()),
			ny:      int(f.Ny()),
			nz:      int(f.Nz()),
			mr:      m.codec.BytesToFloat32s(mrRaw),
			en:      m.codec.BytesToFloat32s(enRaw),
			wr:      m.codec.BytesToFloat32s(wrRaw),
			wi:      m.codec.BytesToFloat32s(wiRaw),
		}
		return nil
	}); err != nil {
		return 0, 0, 0, 0
	}

	for _, p := range parts {
		for lx := range p.nxLocal {
			x := p.xBegin + lx
			for y := range p.ny {
				for z := range p.nz {
					src := lx + p.nxLocal*(y+p.ny*z)
					dst := x + gx*(y+gy*z)
					mx, my, mz, rho := p.mr[4*src], p.mr[4*src+1], p.mr[4*src+2], p.mr[4*src+3]
					e := p.en[src]
					wr := p.wr[src]
					wi := p.wi[src]
					momRho[4*dst] = mx
					momRho[4*dst+1] = my
					momRho[4*dst+2] = mz
					momRho[4*dst+3] = rho
					energy[dst] = e
					waveReal[dst] = wr
					waveImag[dst] = wi

					density = m.maxAbs32(density, rho)
					momentum = m.maxAbs32(momentum, mx, my, mz)
					energyPeak = m.maxAbs32(energyPeak, e)
					wave = m.maxAbs32(wave, wr, wi)
				}
			}
		}
	}
	return density, momentum, energyPeak, wave
}

func (m *ClusterManifold) maxAbs32(peak float32, values ...float32) float32 {
	for _, v := range values {
		if a := float32(math.Abs(float64(v))); a > peak {
			peak = a
		}
	}
	return peak
}

func (m *ClusterManifold) SpectralModes() (omega, real, imag, linewidth []float32) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.ranks) == 0 {
		return nil, nil, nil, nil
	}
	ctx, cancel := m.context()
	defer cancel()
	fut, rel := m.ranks[0].worker.PackFields(ctx, nil)
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return nil, nil, nil, nil
	}
	spec, _ := res.Spectral()
	omRaw, _ := spec.Omega()
	reRaw, _ := spec.Real()
	imRaw, _ := spec.Imag()
	lwRaw, _ := spec.Linewidth()
	return m.codec.BytesToFloat32s(omRaw), m.codec.BytesToFloat32s(reRaw), m.codec.BytesToFloat32s(imRaw), m.codec.BytesToFloat32s(lwRaw)
}

func (m *ClusterManifold) SpectralPeaks() []sensorium.SpectralPeak {
	omega, realPart, imagPart, _ := m.SpectralModes()
	var peaks []sensorium.SpectralPeak
	for i := 1; i+1 < len(omega); i++ {
		power := realPart[i]*realPart[i] + imagPart[i]*imagPart[i]
		left := realPart[i-1]*realPart[i-1] + imagPart[i-1]*imagPart[i-1]
		right := realPart[i+1]*realPart[i+1] + imagPart[i+1]*imagPart[i+1]
		if power > left && power >= right {
			peaks = append(peaks, sensorium.SpectralPeak{Index: i, Frequency: omega[i], Power: power})
		}
	}
	return peaks
}
