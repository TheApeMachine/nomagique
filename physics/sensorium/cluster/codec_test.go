package cluster

import (
	"errors"
	"testing"

	capnp "capnproto.org/go/capnp/v3"
	. "github.com/smartystreets/goconvey/convey"
	"github.com/theapemachine/nomagique/physics/sensorium"
	"github.com/theapemachine/nomagique/physics/sensorium/cluster/proto"
)

func TestWireCodec(t *testing.T) {
	Convey("WireCodec round-trips slices, errors, configs, states, anchors, and health summaries", t, func() {
		var codec WireCodec

		Convey("Primitive slice encoders/decoders preserve values", func() {
			f32 := []float32{-1.25, 0, 3.5}
			So(codec.BytesToFloat32s(codec.Float32sToBytes(f32)), ShouldResemble, f32)
			So(codec.BytesToFloat32s(codec.Float32sToBytes(nil)), ShouldBeNil)

			f64 := []float64{-9.5, 42.125}
			So(codec.BytesToFloat64s(codec.Float64sToBytes(f64)), ShouldResemble, f64)

			u32 := []uint32{1, 0xdeadbeef, 7}
			So(codec.BytesToUint32s(codec.Uint32sToBytes(u32)), ShouldResemble, u32)

			i32 := []int32{-12, 0, 99}
			So(codec.BytesToInt32s(codec.Int32sToBytes(i32)), ShouldResemble, i32)

			i64 := []int64{-99, 0, 1234567890123}
			So(codec.BytesToInt64s(codec.Int64sToBytes(i64)), ShouldResemble, i64)

			flags := []bool{true, false, true, false}
			So(codec.BytesToBools(codec.BoolsToBytes(flags), len(flags)), ShouldResemble, flags)
		})

		Convey("Cap'n Proto structs encode and decode without loss", func() {
			_, seg, err := capnp.NewMessage(capnp.SingleSegment(nil))
			So(err, ShouldBeNil)

			stepErr, err := proto.NewStepError(seg)
			So(err, ShouldBeNil)
			srcCoupled := &sensorium.CoupledStepError{
				Operator: "RemapConservative",
				Index:    4,
				Retry:    true,
				Detail:   "sinkhorn residual exceeded tolerance",
			}
			So(codec.EncodeError(stepErr, srcCoupled), ShouldBeNil)
			decodedErr := codec.DecodeError(stepErr)
			var gotCoupled *sensorium.CoupledStepError
			So(errors.As(decodedErr, &gotCoupled), ShouldBeTrue)
			So(gotCoupled.Operator, ShouldEqual, "RemapConservative")
			So(gotCoupled.Index, ShouldEqual, 4)
			So(gotCoupled.Retry, ShouldBeTrue)
			So(gotCoupled.Detail, ShouldEqual, "sinkhorn residual exceeded tolerance")

			plainErr, err := proto.NewStepError(seg)
			So(err, ShouldBeNil)
			So(codec.EncodeError(plainErr, errors.New("boom")), ShouldBeNil)
			So(codec.DecodeError(plainErr).Error(), ShouldEqual, "boom")

			sc, err := proto.NewSlabConfig(seg)
			So(err, ShouldBeNil)
			wantCfg := sensorium.SlabConfig{
				DeviceID: 2, Rank: 1, Ranks: 3,
				GlobalX: 12, GlobalY: 8, GlobalZ: 8,
				XBegin: 4, XEnd: 8, YZBegin: 20, YZEnd: 44, Halo: 2,
			}
			codec.EncodeSlabConfig(sc, wantCfg)
			So(codec.DecodeSlabConfig(sc), ShouldResemble, wantCfg)

			pc, err := proto.NewPhysicsControls(seg)
			So(err, ShouldBeNil)
			wantCtrl := sensorium.DefaultPhysicsControls()
			wantCtrl.GravityG = 0.025
			wantCtrl.Contacts.Enabled = true
			So(codec.EncodeControls(pc, wantCtrl), ShouldBeNil)
			So(codec.DecodeControls(pc), ShouldResemble, wantCtrl)

			ps, err := proto.NewParticleState(seg)
			So(err, ShouldBeNil)
			wantState := &sensorium.State{
				N:                 2,
				Bytes:             []int64{10, 20},
				Seqs:              []int64{1, 2},
				TokenIDs:          []int64{3, 4},
				ContentIDs:        []int64{5, 6},
				Phase:             []float32{0.1, 0.2},
				Omega:             []float32{1.0, 1.5},
				Energy:            []float32{0.5, 0.6},
				Mass:              []float32{1.1, 1.2},
				Heat:              []float32{0.3, 0.4},
				MaterialEnergy:    []float32{2.1, 2.2},
				Amp:               []float32{0.7, 0.8},
				Pos:               []float32{0.1, 0.2, 0.3, 0.4, 0.5, 0.6},
				Vel:               []float32{0.01, -0.02, 0.03, -0.01, 0.02, -0.03},
				PilotVel:          []float32{0.1, 0, 0, -0.1, 0, 0},
				CoherencePosition: []float32{0.1, 0.2, 0.3, 0.4, 0.5, 0.6},
				PhasePotential:    []float32{-0.5, 0.5},
				Clamped:           []bool{false, true},
				Dark:              []bool{true, false},
			}
			So(codec.EncodeState(ps, wantState), ShouldBeNil)
			So(codec.DecodeState(ps), ShouldResemble, wantState)

			ga, err := proto.NewGlobalAnchors(seg)
			So(err, ShouldBeNil)
			wantAnchors := sensorium.GlobalAnchors{
				UniquePos:        []float32{0.1, 0.2, 0.3},
				UniqueCohPos:     []float32{0.2, 0.3, 0.4},
				UniqueContentIDs: []int64{99},
				ModeSlot:         []int32{0, -1},
				ModeWeight:       []float32{0.75, 0},
			}
			So(codec.EncodeGlobalAnchors(ga, wantAnchors), ShouldBeNil)
			So(codec.DecodeGlobalAnchors(ga), ShouldResemble, wantAnchors)

			hs, err := proto.NewSlabHealthSummary(seg)
			So(err, ShouldBeNil)
			wantHealth := sensorium.SlabHealthSummary{
				Particles:     2,
				InteriorCells: 64,
				GasMass:       3.2,
				GasMomentum:   [3]float64{0.1, -0.2, 0.3},
				Health: sensorium.PhysicsHealth{
					Sources: sensorium.SourceLedger{
						GravityWork: 1.25,
						PilotWork:   -0.5,
					},
				},
			}
			So(codec.EncodeHealthSummary(hs, wantHealth), ShouldBeNil)
			gotHealth, err := codec.DecodeHealthSummary(hs)
			So(err, ShouldBeNil)
			So(gotHealth, ShouldResemble, wantHealth)
		})
	})
}
