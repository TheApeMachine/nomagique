//go:build (darwin && cgo) || (linux && cuda && cgo)

package cluster

import (
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
	"github.com/theapemachine/nomagique/physics/sensorium"
)

func TestClusterManifoldParity(t *testing.T) {
	Convey("ClusterManifold matches single-GPU Manifold physics over real Cap'n Proto TCP links", t, func() {
		startNodes := func(weights ...float64) []string {
			addrs := make([]string, len(weights))
			for i, w := range weights {
				d := &NodeDaemon{}
				addr, err := d.Start(NodeConfig{
					BindAddr:            "127.0.0.1:0",
					AllowVirtualDevices: true,
					VirtualDeviceCount:  1,
					Weights:             []float64{w},
				})
				So(err, ShouldBeNil)
				addrs[i] = addr
				daemon := d
				Reset(func() { _ = daemon.Close() })
			}
			return addrs
		}

		makeParticles := func(gx int) *sensorium.State {
			dx := float32(1.0 / float64(gx))
			n := 12
			st := &sensorium.State{
				N:          n,
				Bytes:      make([]int64, n),
				Seqs:       make([]int64, n),
				TokenIDs:   make([]int64, n),
				ContentIDs: make([]int64, n),
				Phase:      make([]float32, n),
				Omega:      make([]float32, n),
				Energy:     make([]float32, n),
				Mass:       make([]float32, n),
				Heat:       make([]float32, n),
				Amp:        make([]float32, n),
				Pos:        make([]float32, 3*n),
				Vel:        make([]float32, 3*n),
				Clamped:    make([]bool, n),
				Dark:       make([]bool, n),
			}
			for i := range n {
				st.Bytes[i] = int64(i + 1)
				st.Seqs[i] = int64(i)
				st.TokenIDs[i] = int64(10 + i)
				st.ContentIDs[i] = int64(100 + i)
				st.Phase[i] = float32(0.15*float64(i) - 1.0)
				st.Omega[i] = float32(-2.0 + 0.35*float64(i))
				st.Energy[i] = float32(0.2 + 0.05*float64(i%4))
				st.Mass[i] = float32(0.9 + 0.1*float64(i%3))
				st.Heat[i] = float32(0.6 + 0.08*float64(i%5))
				st.Amp[i] = float32(math.Sqrt(float64(st.Energy[i])))
				st.Pos[3*i+0] = float32(math.Mod(0.4*float64(i)+0.35, float64(gx))) * dx
				st.Pos[3*i+1] = float32(0.3 + 0.04*float64(i))
				st.Pos[3*i+2] = float32(0.25 + 0.05*float64(i))
				st.Vel[3*i+0] = float32(0.25 - 0.05*float64(i%5))
				st.Vel[3*i+1] = float32(-0.15 + 0.04*float64(i%4))
				st.Vel[3*i+2] = float32(0.1 - 0.03*float64(i%3))
			}
			return st
		}

		cloneState := func(src *sensorium.State) *sensorium.State {
			var codec WireCodec
			_ = codec
			out := &sensorium.State{
				N:                 src.N,
				Bytes:             append([]int64(nil), src.Bytes...),
				Seqs:              append([]int64(nil), src.Seqs...),
				TokenIDs:          append([]int64(nil), src.TokenIDs...),
				ContentIDs:        append([]int64(nil), src.ContentIDs...),
				Phase:             append([]float32(nil), src.Phase...),
				Omega:             append([]float32(nil), src.Omega...),
				Energy:            append([]float32(nil), src.Energy...),
				Mass:              append([]float32(nil), src.Mass...),
				Heat:              append([]float32(nil), src.Heat...),
				MaterialEnergy:    append([]float32(nil), src.MaterialEnergy...),
				Amp:               append([]float32(nil), src.Amp...),
				Pos:               append([]float32(nil), src.Pos...),
				Vel:               append([]float32(nil), src.Vel...),
				PilotVel:          append([]float32(nil), src.PilotVel...),
				CoherencePosition: append([]float32(nil), src.CoherencePosition...),
				PhasePotential:    append([]float32(nil), src.PhasePotential...),
				Clamped:           append([]bool(nil), src.Clamped...),
				Dark:              append([]bool(nil), src.Dark...),
			}
			return out
		}

		byContentID := func(st *sensorium.State) map[int64]int {
			idx := make(map[int64]int, st.N)
			for i, id := range st.ContentIDs {
				idx[id] = i
			}
			return idx
		}

		Convey("1. Default coupled multi-step physics matches single-GPU Manifold on uneven 3-rank cluster", func() {
			addrs := startNodes(1.0, 2.0, 3.0)
			cm := &ClusterManifold{}
			So(cm.Open(ClusterConfig{Endpoints: addrs, GridX: 8, GridY: 8, GridZ: 8, Timeout: 30 * time.Second}), ShouldBeNil)
			Reset(func() { _ = cm.Close() })

			ref := sensorium.NewManifold(8, 8, 8)
			So(ref, ShouldNotBeNil)
			Reset(func() { _ = ref.Close() })

			pot := []float32{0.1, 0.2, 0.3, 0.4, 0.4, 0.3, 0.2, 0.1}
			met := []float32{1, 1.1, 1.2, 1.3, 1.3, 1.2, 1.1, 1}
			So(cm.SetSpectralGeometry(pot, met), ShouldBeNil)
			So(ref.SetSpectralGeometry(pot, met), ShouldBeNil)

			seed := makeParticles(8)
			stCluster, err := cm.Step(cloneState(seed))
			So(err, ShouldBeNil)
			stRef, err := ref.Step(cloneState(seed))
			So(err, ShouldBeNil)

			for range 2 {
				stCluster, err = cm.Step(nil)
				So(err, ShouldBeNil)
				stRef, err = ref.Step(nil)
				So(err, ShouldBeNil)
			}

			rC := cm.Reading()
			rR := ref.Reading()
			So(rC.IsFinite(), ShouldBeTrue)
			So(math.Abs(rC.Health.Sources.ParticleBalanceResidual), ShouldBeLessThan, 1e-10)
			So(math.Abs(rC.Health.Gas.Mass-rR.Health.Gas.Mass), ShouldBeLessThan, 1e-5)
			So(math.Abs(rC.Health.Gas.Total-rR.Health.Gas.Total), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.GuidanceSpeed-rR.GuidanceSpeed), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.CoherenceMag2-rR.CoherenceMag2), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.KuramotoR-rR.KuramotoR), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.Divergence-rR.Divergence), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.PressureGradNorm-rR.PressureGradNorm), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.ViscosityProxy-rR.ViscosityProxy), ShouldBeLessThan, 1e-5)

			So(stCluster.N, ShouldEqual, stRef.N)
			cIdx := byContentID(stCluster)
			rIdx := byContentID(stRef)
			for _, id := range stRef.ContentIDs {
				ci := cIdx[id]
				ri := rIdx[id]
				So(math.Abs(float64(stCluster.Heat[ci]-stRef.Heat[ri])), ShouldBeLessThan, 1e-4)
				So(math.Abs(float64(stCluster.Energy[ci]-stRef.Energy[ri])), ShouldBeLessThan, 1e-4)
				for a := range 3 {
					So(math.Abs(float64(stCluster.Pos[3*ci+a]-stRef.Pos[3*ri+a])), ShouldBeLessThan, 1e-4)
					So(math.Abs(float64(stCluster.Vel[3*ci+a]-stRef.Vel[3*ri+a])), ShouldBeLessThan, 1e-4)
				}
			}

			cells := 8 * 8 * 8
			mrC, eC, wrC, wiC := make([]float32, 4*cells), make([]float32, cells), make([]float32, cells), make([]float32, cells)
			mrR, eR, wrR, wiR := make([]float32, 4*cells), make([]float32, cells), make([]float32, cells), make([]float32, cells)
			dC, mC, epC, wC := cm.PackFields(mrC, eC, wrC, wiC)
			dR, mR, epR, wR := ref.PackFields(mrR, eR, wrR, wiR)
			So(math.Abs(float64(dC-dR)), ShouldBeLessThan, 1e-4)
			So(math.Abs(float64(mC-mR)), ShouldBeLessThan, 2e-4)
			So(math.Abs(float64(epC-epR)), ShouldBeLessThan, 1e-4)
			So(math.Abs(float64(wC-wR)), ShouldBeLessThan, 1e-4)
			for i := range cells {
				for a := range 4 {
					So(math.Abs(float64(mrC[4*i+a]-mrR[4*i+a])), ShouldBeLessThan, 2e-4)
				}
				So(math.Abs(float64(eC[i]-eR[i])), ShouldBeLessThan, 2e-4)
				So(math.Abs(float64(wrC[i]-wrR[i])), ShouldBeLessThan, 2e-4)
				So(math.Abs(float64(wiC[i]-wiR[i])), ShouldBeLessThan, 2e-4)
			}

			omC, reC, imC, lwC := cm.SpectralModes()
			omR, reR, imR, lwR := ref.SpectralModes()
			So(omC, ShouldResemble, omR)
			So(lwC, ShouldResemble, lwR)
			for i := range reR {
				So(math.Abs(float64(reC[i]-reR[i])), ShouldBeLessThan, 1e-5)
				So(math.Abs(float64(imC[i]-imR[i])), ShouldBeLessThan, 1e-5)
			}
			So(len(cm.SpectralPeaks()), ShouldEqual, len(ref.SpectralPeaks()))
		})

		Convey("2. Captured market_boot.json evolves cleanly with exact balance across uneven ranks", func() {
			payload, err := os.ReadFile("../testdata/market_boot.json")
			So(err, ShouldBeNil)
			boot := &sensorium.State{}
			So(json.Unmarshal(payload, boot), ShouldBeNil)

			addrs := startNodes(1.0, 3.0)
			cm := &ClusterManifold{}
			So(cm.Open(ClusterConfig{Endpoints: addrs, GridX: 64, GridY: 64, GridZ: 64, Timeout: 60 * time.Second}), ShouldBeNil)
			Reset(func() { _ = cm.Close() })

			ref := sensorium.NewManifold(64, 64, 64)
			So(ref, ShouldNotBeNil)
			Reset(func() { _ = ref.Close() })

			_, err = cm.Step(cloneState(boot))
			So(err, ShouldBeNil)
			_, err = ref.Step(cloneState(boot))
			So(err, ShouldBeNil)

			rC := cm.Reading()
			rR := ref.Reading()
			So(rC.IsFinite(), ShouldBeTrue)
			So(math.Abs(rC.Health.Sources.ParticleBalanceResidual), ShouldBeLessThan, 1e-9)
			So(math.Abs(rC.Health.Gas.Mass-rR.Health.Gas.Mass), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.Health.Gas.Total-rR.Health.Gas.Total), ShouldBeLessThan, 1e-3)
			So(math.Abs(rC.GuidanceSpeed-rR.GuidanceSpeed), ShouldBeLessThan, 1e-4)
		})

		Convey("3. Self-gravity Poisson FFT transpose and gravity remap match single-GPU Manifold", func() {
			addrs := startNodes(1.0, 2.0)
			cm := &ClusterManifold{}
			So(cm.Open(ClusterConfig{Endpoints: addrs, GridX: 8, GridY: 8, GridZ: 8, Timeout: 30 * time.Second}), ShouldBeNil)
			Reset(func() { _ = cm.Close() })

			ref := sensorium.NewManifold(8, 8, 8)
			So(ref, ShouldNotBeNil)
			Reset(func() { _ = ref.Close() })

			ctrl := sensorium.DefaultPhysicsControls()
			ctrl.GravityG = 0.02
			So(cm.SetPhysicsControls(ctrl), ShouldBeNil)
			So(ref.SetPhysicsControls(ctrl), ShouldBeNil)

			seed := makeParticles(8)
			_, err := cm.Step(cloneState(seed))
			So(err, ShouldBeNil)
			_, err = ref.Step(cloneState(seed))
			So(err, ShouldBeNil)

			rC := cm.Reading()
			rR := ref.Reading()
			So(rC.Health.Sources.GravityFieldEnergy, ShouldNotBeZeroValue)
			So(math.Abs(rC.Health.Sources.GravityFieldEnergy-rR.Health.Sources.GravityFieldEnergy), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.Health.Sources.GravityWork-rR.Health.Sources.GravityWork), ShouldBeLessThan, 1e-5)
			So(math.Abs(rC.Health.Sources.GravityBalanceResidual), ShouldBeLessThan, 1e-5)
			So(math.Abs(rC.Health.Gas.Total-rR.Health.Gas.Total), ShouldBeLessThan, 1e-4)
			So(math.Abs(rC.Health.Sources.ParticleBalanceResidual), ShouldBeLessThan, 1e-10)

			Convey("3b. Boundary-crossing particles under gravity remap conserve energy and match single-GPU Manifold", func() {
				dx := float32(1.0 / 8.0)
				boundary := &sensorium.State{
					N:          4,
					Bytes:      []int64{1, 2, 3, 4},
					Seqs:       []int64{0, 1, 2, 3},
					TokenIDs:   []int64{1, 2, 3, 4},
					ContentIDs: []int64{901, 902, 903, 904},
					Phase:      []float32{0.1, 0.2, -0.1, -0.2},
					Omega:      []float32{-0.8, 0.8, -0.4, 0.4},
					Energy:     []float32{0.25, 0.25, 0.3, 0.3},
					Mass:       []float32{1.0, 1.0, 1.2, 1.2},
					Heat:       []float32{0.8, 0.8, 1.0, 1.0},
					Amp:        []float32{0.5, 0.5, float32(math.Sqrt(0.3)), float32(math.Sqrt(0.3))},
					// Split on uneven 2-rank grid (NX=8, w=(1,2)): boundary at X=3 (3*dx) and periodic wrap X=8 (8*dx -> 0).
					Pos: []float32{
						3*dx - 0.004, 0.5, 0.5,
						3*dx + 0.004, 0.5, 0.5,
						8*dx - 0.004, 0.5, 0.5,
						0.004, 0.5, 0.5,
					},
					Vel: []float32{
						0.9, 0, 0,
						-0.9, 0, 0,
						0.9, 0, 0,
						-0.9, 0, 0,
					},
					Clamped: []bool{false, false, false, false},
					Dark:    []bool{false, false, false, false},
				}

				addrsB := startNodes(1.0, 2.0)
				cmB := &ClusterManifold{}
				So(cmB.Open(ClusterConfig{Endpoints: addrsB, GridX: 8, GridY: 8, GridZ: 8, Timeout: 30 * time.Second}), ShouldBeNil)
				Reset(func() { _ = cmB.Close() })
				refB := sensorium.NewManifold(8, 8, 8)
				So(refB, ShouldNotBeNil)
				Reset(func() { _ = refB.Close() })

				So(cmB.SetPhysicsControls(ctrl), ShouldBeNil)
				So(refB.SetPhysicsControls(ctrl), ShouldBeNil)

				stC, err := cmB.Step(cloneState(boundary))
				So(err, ShouldBeNil)
				stR, err := refB.Step(cloneState(boundary))
				So(err, ShouldBeNil)

				rBC := cmB.Reading()
				rBR := refB.Reading()
				So(math.Abs(rBC.Health.Sources.GravityFieldEnergy-rBR.Health.Sources.GravityFieldEnergy), ShouldBeLessThan, 1e-4)
				So(math.Abs(rBC.Health.Sources.GravityRemapWork-rBR.Health.Sources.GravityRemapWork), ShouldBeLessThan, 1e-5)
				So(math.Abs(rBC.Health.Sources.GravityRemapResidual-rBR.Health.Sources.GravityRemapResidual), ShouldBeLessThan, 1e-5)
				So(math.Abs(rBC.Health.Sources.GravityBalanceResidual), ShouldBeLessThan, 1e-5)
				So(math.Abs(rBC.Health.Gas.Total-rBR.Health.Gas.Total), ShouldBeLessThan, 1e-4)
				So(math.Abs(rBC.Health.Sources.ParticleBalanceResidual), ShouldBeLessThan, 1e-10)
				So(stC.N, ShouldEqual, stR.N)
				cIdx := byContentID(stC)
				rIdx := byContentID(stR)
				for _, id := range stR.ContentIDs {
					ci := cIdx[id]
					ri := rIdx[id]
					So(math.Abs(float64(stC.Heat[ci]-stR.Heat[ri])), ShouldBeLessThan, 1e-4)
					for a := range 3 {
						So(math.Abs(float64(stC.Pos[3*ci+a]-stR.Pos[3*ri+a])), ShouldBeLessThan, 1e-4)
						So(math.Abs(float64(stC.Vel[3*ci+a]-stR.Vel[3*ri+a])), ShouldBeLessThan, 1e-4)
					}
				}
			})
		})

		Convey("4. Hertz contacts across X-slab boundaries match single-GPU Manifold", func() {
			addrs := startNodes(1.0, 1.0)
			cm := &ClusterManifold{}
			So(cm.Open(ClusterConfig{Endpoints: addrs, GridX: 8, GridY: 8, GridZ: 8, Timeout: 30 * time.Second}), ShouldBeNil)
			Reset(func() { _ = cm.Close() })

			ref := sensorium.NewManifold(8, 8, 8)
			So(ref, ShouldNotBeNil)
			Reset(func() { _ = ref.Close() })

			ctrl := sensorium.DefaultPhysicsControls()
			ctrl.Contacts.Enabled = true
			ctrl.Contacts.Radius = 0.04
			ctrl.Contacts.YoungModulus = 50
			ctrl.Contacts.RelaxationTime = 0.05
			ctrl.Contacts.Conductivity = 0.1
			ctrl.Contacts.CV = 1.0
			So(cm.SetPhysicsControls(ctrl), ShouldBeNil)
			So(ref.SetPhysicsControls(ctrl), ShouldBeNil)

			dx := float32(1.0 / 8.0)
			seed := &sensorium.State{
				N:          2,
				Bytes:      []int64{1, 2},
				Seqs:       []int64{0, 1},
				TokenIDs:   []int64{1, 2},
				ContentIDs: []int64{701, 702},
				Phase:      []float32{0.1, -0.1},
				Omega:      []float32{-0.5, 0.5},
				Energy:     []float32{0.3, 0.3},
				Mass:       []float32{1.0, 1.0},
				Heat:       []float32{0.8, 1.2},
				Amp:        []float32{float32(math.Sqrt(0.3)), float32(math.Sqrt(0.3))},
				// Slab boundary at X=4 -> x=0.5; overlap across x=0.5 +/- 0.015 < 2*R.
				Pos:     []float32{4*dx - 0.015, 0.5, 0.5, 4*dx + 0.015, 0.5, 0.5},
				Vel:     []float32{0.3, 0, 0, -0.3, 0, 0},
				Clamped: []bool{false, false},
				Dark:    []bool{false, false},
			}

			stC, err := cm.Step(cloneState(seed))
			So(err, ShouldBeNil)
			stR, err := ref.Step(cloneState(seed))
			So(err, ShouldBeNil)

			rC := cm.Reading()
			rR := ref.Reading()
			So(math.Abs(rC.Health.Sources.ContactMaterialWork-rR.Health.Sources.ContactMaterialWork), ShouldBeLessThan, 1e-5)
			So(math.Abs(rC.Health.Sources.ContactToHeat-rR.Health.Sources.ContactToHeat), ShouldBeLessThan, 1e-5)
			So(math.Abs(rC.Health.Sources.ParticleBalanceResidual), ShouldBeLessThan, 1e-10)
			cIdx := byContentID(stC)
			rIdx := byContentID(stR)
			for _, id := range stR.ContentIDs {
				So(math.Abs(float64(stC.Vel[3*cIdx[id]]-stR.Vel[3*rIdx[id]])), ShouldBeLessThan, 1e-4)
			}
		})

		Convey("5. Cross-slab migration and AddBatch/Remove keep particle conservation intact", func() {
			addrs := startNodes(1.0, 1.0)
			cm := &ClusterManifold{}
			So(cm.Open(ClusterConfig{Endpoints: addrs, GridX: 8, GridY: 8, GridZ: 8, Timeout: 30 * time.Second}), ShouldBeNil)
			Reset(func() { _ = cm.Close() })

			dx := float32(1.0 / 8.0)
			seed := &sensorium.State{
				N:          2,
				Bytes:      []int64{1, 2},
				Seqs:       []int64{0, 1},
				TokenIDs:   []int64{1, 2},
				ContentIDs: []int64{801, 802},
				Phase:      []float32{0.2, 0.4},
				Omega:      []float32{-1.0, 1.0},
				Energy:     []float32{0.25, 0.25},
				Mass:       []float32{1.0, 1.0},
				Heat:       []float32{0.9, 0.9},
				Amp:        []float32{0.5, 0.5},
				Pos:        []float32{3.99 * dx, 0.5, 0.5, 7.99 * dx, 0.5, 0.5},
				Vel:        []float32{0.8, 0, 0, 0.8, 0, 0},
				Clamped:    []bool{false, false},
				Dark:       []bool{false, false},
			}
			cm.AddBatch(seed)
			var st *sensorium.State
			var err error
			for range 3 {
				st, err = cm.Step(nil)
				So(err, ShouldBeNil)
				So(st.N, ShouldEqual, 2)
				So(math.Abs(cm.Reading().Health.Sources.ParticleBalanceResidual), ShouldBeLessThan, 1e-10)
			}
			rem, err := cm.Remove([]int64{801})
			So(err, ShouldBeNil)
			So(rem, ShouldEqual, 1)
			st, err = cm.Step(nil)
			So(err, ShouldBeNil)
			So(st.N, ShouldEqual, 1)
			So(st.ContentIDs[0], ShouldEqual, int64(802))
		})

		Convey("6. Synchronized macro rollback restores all slabs after a mid-step failure", func() {
			addrs := startNodes(1.0, 2.0)
			cm := &ClusterManifold{}
			So(cm.Open(ClusterConfig{Endpoints: addrs, GridX: 8, GridY: 8, GridZ: 8, Timeout: 30 * time.Second}), ShouldBeNil)
			Reset(func() { _ = cm.Close() })

			st, err := cm.Step(makeParticles(8))
			So(err, ShouldBeNil)
			savedTime := cm.Reading().Health.Integrator.Time
			savedN := st.N
			savedGas := cm.Reading().Health.Gas.Total

			// Force Sinkhorn nonconvergence after hydro advances on all slabs.
			failCtrl := sensorium.DefaultPhysicsControls()
			failCtrl.RemapIterations = 1
			failCtrl.MaxRetries = 0
			So(cm.SetPhysicsControls(failCtrl), ShouldBeNil)

			_, err = cm.Step(nil)
			So(err, ShouldNotBeNil)

			// Verify cluster rolled back cleanly and continues advancing with restored controls.
			So(cm.State().N, ShouldEqual, savedN)
			So(cm.Reading().Health.Integrator.Time, ShouldEqual, savedTime)

			goodCtrl := sensorium.DefaultPhysicsControls()
			So(cm.SetPhysicsControls(goodCtrl), ShouldBeNil)
			stNext, err := cm.Step(nil)
			So(err, ShouldBeNil)
			So(stNext.N, ShouldEqual, savedN)
			So(cm.Reading().Health.Gas.Total, ShouldBeGreaterThan, 0)
			So(math.Abs(cm.Reading().Health.Sources.ParticleBalanceResidual), ShouldBeLessThan, 1e-10)
			_ = savedGas
		})
	})
}
