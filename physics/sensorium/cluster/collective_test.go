package cluster

import (
	"math"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
	"github.com/theapemachine/nomagique/physics/sensorium"
)

func TestCollective(t *testing.T) {
	Convey("Collective performs associative reductions, FFT transposes, Sinkhorn merges, and health aggregation", t, func() {
		var col Collective

		Convey("TransposeSlabsToPencils and TransposePencilsToSlabs are exact inverses", func() {
			var part Partitioner
			plan, err := part.Build(8, 6, 4, []NodeSlot{
				{Endpoint: "n0", Device: sensorium.Device{ID: 0}, Weight: 1},
				{Endpoint: "n1", Device: sensorium.Device{ID: 1}, Weight: 3},
			})
			So(err, ShouldBeNil)

			slabSpectra := make([][]float32, len(plan.Slabs))
			for r, s := range plan.Slabs {
				nx := s.XEnd - s.XBegin
				slabSpectra[r] = make([]float32, nx*6*4*2)
				for lx := range nx {
					gx := s.XBegin + lx
					for y := range 6 {
						for z := range 4 {
							idx := ((lx*6 + y)*4 + z) * 2
							slabSpectra[r][idx] = float32(gx*100 + y*10 + z)
							slabSpectra[r][idx+1] = -float32(gx + y + z)
						}
					}
				}
			}

			pencils := col.TransposeSlabsToPencils(plan, slabSpectra)
			So(len(pencils), ShouldEqual, 2)
			back := col.TransposePencilsToSlabs(plan, pencils)
			So(back, ShouldResemble, slabSpectra)
		})

		Convey("CompReal, MergeColPartials, and AndersonMix converge and select max-weight refVel", func() {
			var cr CompReal
			a := cr.FromFloat64(10.0)
			b := cr.FromFloat64(1e-7)
			sum := a.Add(b)
			So(sum.Greater(a), ShouldBeTrue)

			p0 := []float32{2, 0, 1.5, 4}
			p1 := []float32{3, 0, 2.0, 2}
			v0 := []float32{1, 2, 3}
			v1 := []float32{-4, -5, -6}
			ls, ref, cols, err := col.MergeColPartials(1, [][]float32{p0, p1}, [][]float32{v0, v1}, []float32{2.0})
			So(err, ShouldBeNil)
			So(ref, ShouldResemble, v1)
			So(ls[0], ShouldEqual, float32(3))
			So(ls[3], ShouldEqual, float32(6))
			expectedTotal := math.Log(math.Exp(3)*(2.0+1.5*math.Exp(-1.0)))
			expectedCol := math.Log(2.0) - expectedTotal
			So(float64(cols[0]+cols[1]), ShouldAlmostEqual, expectedCol, 1e-5)

			var mix AndersonMix
			prop := mix.Propose([]float64{1, 2}, []float64{0.1, -0.2})
			So(prop, ShouldResemble, []float64{1, 2})
			prop2 := mix.Propose([]float64{0.9, 2.1}, []float64{-0.1, -0.1})
			So(len(prop2), ShouldEqual, 2)
			mix.Clear()
		})

		Convey("MergeTopAnchors and MergeCoherenceAccums preserve global winners and associative sums", func() {
			anchors := col.MergeTopAnchors(2, [][]sensorium.AnchorCandidate{
				{{Mode: 0, ContentID: 1, Amp: 0.4, Pos: [3]float32{0.1, 0.2, 0.3}}, {Mode: 1, ContentID: 2, Amp: 0.9}},
				{{Mode: 0, ContentID: 1, Amp: 0.4, Pos: [3]float32{0.1, 0.2, 0.3}}, {Mode: 0, ContentID: 3, Amp: 0.8}},
			})
			So(anchors.ModeSlot[0], ShouldBeGreaterThanOrEqualTo, 0)
			So(anchors.ModeWeight[0], ShouldEqual, float32(0.8))
			So(anchors.UniqueContentIDs, ShouldResemble, []int64{3, 1, 2})

			w0 := []uint32{
				math.Float32bits(1.25), math.Float32bits(-0.5), 0, 0, 0, 0,
				10, 0,
			}
			w1 := []uint32{
				math.Float32bits(2.0), math.Float32bits(1.5), 0, 0, 0, 0,
				5, 1,
			}
			merged := col.MergeCoherenceAccums([][]uint32{w0, w1})
			So(math.Float32frombits(merged[0]), ShouldAlmostEqual, 3.25, 1e-6)
			So(math.Float32frombits(merged[1]), ShouldAlmostEqual, 1.0, 1e-6)
			So(uint64(merged[6])|(uint64(merged[7])<<32), ShouldEqual, uint64(5|(1<<32)))
		})

		Convey("ThermalSigma, MergeStability, MergePilotHealth, and MergeHealthAndReading match scalars", func() {
			stab := col.MergeStability([]sensorium.StabilitySummary{
				{MaxRate: 2, ContactDT: 0.01, ContactElastic: 0.4},
				{MaxRate: 5, ContactDT: 0.005, ContactElastic: 0.6},
			})
			So(stab.MaxRate, ShouldEqual, 5)
			So(stab.ContactDT, ShouldEqual, 0.005)
			So(stab.ContactElastic, ShouldAlmostEqual, 1.0, 1e-9)

			used, raw, uniform, err := col.ThermalSigma(2, 2.0, 4.0, sensorium.ModelUnits{Hbar: 1, Boltzmann: 1}, [3]float64{1, 1, 1})
			So(err, ShouldBeNil)
			So(uniform, ShouldBeFalse)
			So(raw, ShouldAlmostEqual, 0.5, 1e-9)
			So(used, ShouldAlmostEqual, 0.5, 1e-6)

			pilot := col.MergePilotHealth([]sensorium.PilotSummary{
				{Densities: []float64{1, 3}, MaxErr: 1e-5, Speed2Sum: 4, MaxSpeed: 2, Disp2Sum: 0.04, MaxDisp: 0.2},
				{Densities: []float64{2, 4}, MaxErr: 2e-5, Speed2Sum: 12, MaxSpeed: 3, Disp2Sum: 0.12, MaxDisp: 0.3},
			})
			So(pilot.MinDensity, ShouldEqual, 1)
			So(pilot.SpeedMax, ShouldEqual, 3)
			So(pilot.SpeedRMS, ShouldAlmostEqual, 2.0, 1e-9)

			h, r := col.MergeHealthAndReading([]sensorium.SlabHealthSummary{
				{Particles: 2, GasMass: 1.5, MinDensity: 0.2, CosSum: 1, SinSum: 0, CoherenceMag2Sum: 16},
				{Particles: 2, GasMass: 2.5, MinDensity: 0.1, CosSum: 1, SinSum: 0},
			}, 0, 64, 8, sensorium.IntegratorHealth{AcceptedDT: 0.01}, 1e-8, 2e-8)
			So(h.Gas.Mass, ShouldAlmostEqual, 4.0, 1e-9)
			So(h.Gas.MinDensity, ShouldAlmostEqual, 0.1, 1e-9)
			So(h.Sources.ParticleBalanceResidual, ShouldEqual, 1e-8)
			So(r.KuramotoR, ShouldAlmostEqual, 0.5, 1e-9)
			So(r.CoherenceMag2, ShouldAlmostEqual, 16.0/64.0, 1e-9)
		})
	})
}
