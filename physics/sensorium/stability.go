package sensorium

/*
stabilityCache tracks the most recent valid PIC deposition and stability bound
so redundant depositDual and HydroRates dispatches are skipped across unchanged
step and substep boundaries.
*/
type stabilityCache struct {
	valid           bool
	depositBooked   bool
	hasHydroEnergy  bool
	bound           float64
	hydroEnergy     float64
	depositResidual float64
	limits          IntegratorHealth
}

func (s *stabilityCache) invalidate() {
	s.valid = false
	s.depositBooked = false
	s.hasHydroEnergy = false
}

func (s *stabilityCache) clearBooking() {
	s.depositBooked = false
}

func (s *stabilityCache) recordDeposit(energy, residual float64) {
	s.hydroEnergy = energy
	s.depositResidual = residual
	s.hasHydroEnergy = true
	s.depositBooked = true
	s.valid = false
}

func (s *stabilityCache) recordLimit(bound float64, limits IntegratorHealth) {
	s.bound = bound
	s.limits = limits
	s.valid = true
}

func (s *stabilityCache) applyCached(health *PhysicsHealth) (float64, bool) {
	if !s.valid {
		return 0, false
	}
	health.Integrator.HyperbolicDT = s.limits.HyperbolicDT
	health.Integrator.ViscousDT = s.limits.ViscousDT
	health.Integrator.ThermalDT = s.limits.ThermalDT
	health.Integrator.ParticleDT = s.limits.ParticleDT
	health.Integrator.PhaseDT = s.limits.PhaseDT
	health.Integrator.CombinedDT = s.limits.CombinedDT
	health.Integrator.ContactDT = s.limits.ContactDT
	if !s.depositBooked {
		health.Sources.PICDepositEnergyResidual += s.depositResidual
		s.depositBooked = true
	}
	return s.bound, true
}

func (s *stabilityCache) hydroEnergyOr(compute func() float64) float64 {
	if s.hasHydroEnergy {
		return s.hydroEnergy
	}
	return compute()
}
