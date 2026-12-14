package sensorium

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestStabilityCache(t *testing.T) {
	Convey("Given a stabilityCache recording a deposit and stability limit", t, func() {
		var cache stabilityCache
		health := PhysicsHealth{}

		_, hit := cache.applyCached(&health)
		So(hit, ShouldBeFalse)

		cache.recordDeposit(12.5, 1e-6)
		So(cache.hydroEnergyOr(func() float64 { return -1 }), ShouldEqual, 12.5)

		limits := IntegratorHealth{
			HyperbolicDT: 0.004,
			ViscousDT:    0.1,
			ThermalDT:    0.2,
			ParticleDT:   0.3,
			PhaseDT:      0.125,
			CombinedDT:   0.0039,
			ContactDT:    0.05,
		}
		cache.recordLimit(0.0039, limits)

		Convey("Cached hits preserve integrator limits without double-booking deposit residual", func() {
			bound, ok := cache.applyCached(&health)
			So(ok, ShouldBeTrue)
			So(bound, ShouldEqual, 0.0039)
			So(health.Integrator.CombinedDT, ShouldEqual, 0.0039)
			So(health.Integrator.HyperbolicDT, ShouldEqual, 0.004)
			So(health.Sources.PICDepositEnergyResidual, ShouldEqual, 0)
		})

		Convey("Clearing booking before a new step books the deposit residual once", func() {
			fresh := PhysicsHealth{}
			cache.clearBooking()
			bound, ok := cache.applyCached(&fresh)
			So(ok, ShouldBeTrue)
			So(bound, ShouldEqual, 0.0039)
			So(fresh.Sources.PICDepositEnergyResidual, ShouldEqual, 1e-6)

			// Second lookup within the same step does not book again.
			bound, ok = cache.applyCached(&fresh)
			So(ok, ShouldBeTrue)
			So(bound, ShouldEqual, 0.0039)
			So(fresh.Sources.PICDepositEnergyResidual, ShouldEqual, 1e-6)
		})

		Convey("Invalidate clears cached state and hydro energy", func() {
			cache.invalidate()
			_, ok := cache.applyCached(&health)
			So(ok, ShouldBeFalse)
			So(cache.hydroEnergyOr(func() float64 { return 99 }), ShouldEqual, 99)
		})
	})
}
