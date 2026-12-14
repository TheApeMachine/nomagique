@0x84f11a8ceb868f6f;

using Go = import "/go.capnp";
$Go.package("proto");
$Go.import("github.com/theapemachine/nomagique/physics/sensorium/cluster/proto");

enum Side {
  left @0;
  right @1;
}

enum HaloKind {
  depositRightGhost @0;
  hydro @1;
  hydroWork1 @2;
  fluxBase @3;
  phi @4;
  phiPrior @5;
  psi @6;
  contactGhosts @7;
  depositBothGhosts @8;
}

enum CheckpointOp {
  capture @0;
  restore @1;
  invalidate @2;
}

struct DeviceInfo {
  id @0 :Int32;
  backend @1 :Text;
  name @2 :Text;
  memoryBytes @3 :UInt64;
  computeUnits @4 :UInt32;
  weight @5 :Float64;
}

struct SlabConfig {
  deviceID @0 :Int32;
  rank @1 :Int32;
  ranks @2 :Int32;
  globalX @3 :Int32;
  globalY @4 :Int32;
  globalZ @5 :Int32;
  xBegin @6 :Int32;
  xEnd @7 :Int32;
  yzBegin @8 :Int32;
  yzEnd @9 :Int32;
  halo @10 :Int32;
}

struct PeerTopology {
  leftAddr @0 :Text;
  rightAddr @1 :Text;
}

struct StepError {
  hasError @0 :Bool;
  operator @1 :Text;
  index @2 :Int32;
  retry @3 :Bool;
  detail @4 :Text;
  plainError @5 :Text;
}

struct ContactMaterial {
  enabled @0 :Bool;
  radius @1 :Float64;
  youngModulus @2 :Float64;
  poissonRatio @3 :Float64;
  relaxationTime @4 :Float64;
  conductivity @5 :Float64;
  cv @6 :Float64;
}

struct PhysicsControls {
  contacts @0 :ContactMaterial;
  hbar @1 :Float64;
  boltzmann @2 :Float64;
  cfl @3 :Float64;
  particleCells @4 :Float64;
  phaseRadians @5 :Float64;
  etaPressure @6 :Float64;
  etaSync @7 :Float64;
  maxStep @8 :Float64;
  maxSubsteps @9 :Int32;
  maxRetries @10 :Int32;
  gravityG @11 :Float64;
  remapWidthCells @12 :Float64;
  remapTolerance @13 :Float64;
  remapIterations @14 :Int32;
  pilotTolerance @15 :Float64;
}

struct ParticleState {
  n @0 :Int32;
  bytes @1 :Data;
  seqs @2 :Data;
  tokenIDs @3 :Data;
  contentIDs @4 :Data;
  phase @5 :Data;
  omega @6 :Data;
  energy @7 :Data;
  mass @8 :Data;
  heat @9 :Data;
  materialEnergy @10 :Data;
  amp @11 :Data;
  pos @12 :Data;
  vel @13 :Data;
  pilotVel @14 :Data;
  coherencePosition @15 :Data;
  phasePotential @16 :Data;
  clamped @17 :Data;
  dark @18 :Data;
}

struct SlabFields {
  nxLocal @0 :Int32;
  ny @1 :Int32;
  nz @2 :Int32;
  xBegin @3 :Int32;
  momRho @4 :Data;
  energy @5 :Data;
  waveReal @6 :Data;
  waveImag @7 :Data;
}

struct SpectralModesData {
  omega @0 :Data;
  real @1 :Data;
  imag @2 :Data;
  linewidth @3 :Data;
}

struct DepositSummary {
  depositedEnergy @0 :Float64;
  materialTotal @1 :Float64;
}

struct StabilitySummary {
  maxRate @0 :Float64;
  hyperbolicRate @1 :Float64;
  viscousRate @2 :Float64;
  thermalRate @3 :Float64;
  maxSpeed @4 :Float64;
  maxPhaseRate @5 :Float64;
  contactDT @6 :Float64;
  contactElastic @7 :Float64;
}

struct ContactSummary {
  enabled @0 :Bool;
  limitedDT @1 :Float64;
  elasticEnergy @2 :Float64;
  contactToHeat @3 :Float64;
  contactMaterialWork @4 :Float64;
}

struct GravitySummary {
  maxAccel @0 :Float64;
  fieldEnergy @1 :Float64;
  workDelta @2 :Float64;
}

struct GasSummary {
  energyBefore @0 :Float64;
  energyAfter @1 :Float64;
  viscousToHeat @2 :Float64;
  thermalConductionNet @3 :Float64;
  gravityWork @4 :Float64;
  gravityRebuildChange @5 :Float64;
  gravityFieldEnergy @6 :Float64;
}

struct RemapCellSummary {
  activeCount @0 :Int32;
  cellsMass @1 :Float64;
  gridEnergy @2 :Float64;
  gridMomentum @3 :List(Float64);
  absGridMomentum @4 :List(Float64);
}

struct RemapCommitSummary {
  maxMarginalResidual @0 :Float64;
  iterations @1 :Int32;
  massRoundoffScale @2 :Float64;
  mixingTotal @3 :Float64;
  energyResidual @4 :Float64;
  momentumResidual @5 :List(Float64);
  widthCells @6 :Float64;
  gravityFieldEnergy @7 :Float64;
  gravityRemapWork @8 :Float64;
  gravityRemapError @9 :Float64;
}

struct PlanckSummary {
  toOscillator @0 :Float64;
  roundoff @1 :Float64;
}

struct AnchorCandidate {
  mode @0 :Int32;
  contentID @1 :Int64;
  amp @2 :Float32;
  pos @3 :List(Float32);
  cohPos @4 :List(Float32);
}

struct GlobalAnchors {
  uniquePos @0 :Data;
  uniqueCohPos @1 :Data;
  uniqueContentIDs @2 :Data;
  modeSlot @3 :Data;
  modeWeight @4 :Data;
}

struct PilotSummary {
  pilotWork @0 :Float64;
  densities @1 :Data;
  speed2Sum @2 :Float64;
  disp2Sum @3 :Float64;
  maxErr @4 :Float64;
  maxSpeed @5 :Float64;
  maxDisp @6 :Float64;
}

struct PilotHealth {
  densityP01 @0 :Float64;
  densityP10 @1 :Float64;
  densityMedian @2 :Float64;
  integrationErrorMax @3 :Float64;
  speedRMS @4 :Float64;
  speedMax @5 :Float64;
  displacementRMS @6 :Float64;
  displacementMax @7 :Float64;
  minDensity @8 :Float64;
}

struct IntegratorHealth {
  contactDT @0 :Float64;
  requestedDT @1 :Float64;
  targetDT @2 :Float64;
  acceptedDT @3 :Float64;
  lastDT @4 :Float64;
  minDT @5 :Float64;
  time @6 :Float64;
  hyperbolicDT @7 :Float64;
  viscousDT @8 :Float64;
  thermalDT @9 :Float64;
  particleDT @10 :Float64;
  phaseDT @11 :Float64;
  combinedDT @12 :Float64;
  substeps @13 :Int32;
  rejections @14 :Int32;
}

struct PhysicsHealthBlob {
  rawJson @0 :Data;
}

struct SlabHealthSummary {
  particles @0 :Int32;
  interiorCells @1 :Int32;
  gasMass @2 :Float64;
  gasInternal @3 :Float64;
  gasKinetic @4 :Float64;
  gasTotal @5 :Float64;
  gasMomentum @6 :List(Float64);
  minDensity @7 :Float64;
  minPressure @8 :Float64;
  minTemperature @9 :Float64;
  maxSpeed @10 :Float64;
  maxSound @11 :Float64;
  maxMach @12 :Float64;
  vorticity2Sum @13 :Float64;
  vorticityMax @14 :Float64;
  strain2Sum @15 :Float64;
  strainMax @16 :Float64;
  viscousPower @17 :Float64;
  disagreementSum @18 :Float64;
  disagreementMax @19 :Float64;
  disagreementCount @20 :Int32;
  auxCount @21 :Int32;
  coldMovingCells @22 :Int32;
  particleThermal @23 :Float64;
  particleOsc @24 :Float64;
  particleKinetic @25 :Float64;
  particleMaterialTotal @26 :Float64;
  particleEnergyDisagreement @27 :Float64;
  projectedNorm @28 :Float64;
  divAbsSum @29 :Float64;
  speed2Sum @30 :Float64;
  press2Sum @31 :Float64;
  strainObsSum @32 :Float64;
  coherenceMag2Sum @33 :Float64;
  cosSum @34 :Float64;
  sinSum @35 :Float64;
  healthJson @36 :Data;
}

interface PeerLink {
  pushHalo @0 (kind :HaloKind, side :Side, tag :UInt64, payload :Data) -> (ok :Bool);
  pushParticles @1 (side :Side, tag :UInt64, particles :ParticleState) -> (ok :Bool);
}

interface Worker {
  configure @0 (config :SlabConfig, topology :PeerTopology) -> (err :StepError);
  setPhysics @1 (controls :PhysicsControls) -> (err :StepError);
  setSpectralGeometry @2 (potential :Data, metricVolume :Data) -> (err :StepError);
  loadParticles @3 (state :ParticleState) -> (err :StepError);
  storeParticles @4 () -> (state :ParticleState, err :StepError);
  packFields @5 () -> (fields :SlabFields, spectral :SpectralModesData, err :StepError);
  checkpoint @6 (op :CheckpointOp, slot :Int32) -> (err :StepError);
  beginMacroHealth @7 (priorGravityField :Float64, exogenous :Float64) -> (err :StepError);
  setStepDeltaT @8 (dt :Float32, physicalTime :Float64) -> (err :StepError);
  particleTotals @9 () -> (mass :Float64, thermal :Float64, osc :Float64, kinetic :Float64, momentum :List(Float64), materialTotal :Float64);
  depositMaterial @10 () -> (summary :DepositSummary, err :StepError);
  finalizeDepositResidual @11 (globalDeposited :Float64, globalMaterial :Float64, isPrimary :Bool) -> (summary :StabilitySummary, depositedInterior :Float64, err :StepError);
  applyStabilityLimits @12 (global :StabilitySummary) -> (bound :Float64, err :StepError);
  exchangeHalo @13 (kind :HaloKind, tag :UInt64) -> (interiorEnergy :Float64, err :StepError);
  migrateParticles @14 (tag :UInt64) -> (remaining :Int32, err :StepError);
  contactKick @15 (dt :Float32, ratesOnly :Bool) -> (summary :ContactSummary, err :StepError);
  poissonInitForwardYZ @16 (gravityG :Float32) -> (yzSpectrum :Data, err :StepError);
  poissonPencilPass @17 (pencils :Data) -> (pencilsOut :Data, err :StepError);
  poissonBackwardExport @18 (transposed :Data) -> (err :StepError);
  gravityKick @19 (dt :Float32, stage :Int32, globalFieldEnergy :Float64, saveStage :Bool, isPrimary :Bool) -> (workDelta :Float64, err :StepError);
  hydroStage1 @20 (dt :Float32) -> (err :StepError);
  hydroStage2Budget @21 (dt :Float32) -> (gas :GasSummary, err :StepError);
  gravityCompatibleFinalize @22 (dt :Float32, beforeEnergy :Float64, gravityWorkDelta :Float64, fieldBefore :Float64, fieldAfter :Float64, isPrimary :Bool) -> (compatWork :Float64, err :StepError);
  exportDual @23 () -> (err :StepError);
  gatherDual @24 (dt :Float32) -> (gatheredPos :Data, gatheredMass :Data, stats :RemapCellSummary, err :StepError);
  remapRowStep @25 (posGlobal :Data, colsGlobal :Data, width :Float32, massScale :Float32, resetCols :Bool) -> (err :StepError);
  remapColPartial @26 (posGlobal :Data, width :Float32, massScale :Float32) -> (partial :Data, peakVel :Data, err :StepError);
  remapResidual @27 (colsGlobal :Data, np :Int32, width :Float32, massScale :Float32) -> (worst :Float32, err :StepError);
  gravityRemapPhiSample @28 () -> (atParticle :Data, err :StepError);
  remapMoments1 @29 (lsGlobal :Data, refVel :Data, width :Float32, massScale :Float32) -> (moments :Data, err :StepError);
  remapMoments2 @30 (lsGlobal :Data, refVel :Data, deltaVel :Data, atParticle :Data, width :Float32, massScale :Float32, gravity :Bool) -> (varWork :Data, err :StepError);
  remapCommit @31 (velLocal :Data, heatLocal :Data, totalLocal :Data, gravWorkLocal :Data, summary :RemapCommitSummary, isPrimary :Bool) -> (err :StepError);
  planckExchange @32 (dt :Float32) -> (summary :PlanckSummary, bathTempSum :Float64, bathMassSum :Float64, err :StepError);
  topAnchorCandidates @33 () -> (candidates :List(AnchorCandidate), err :StepError);
  coherenceAccumulate @34 (dt :Float32, globalSigma :Float64, anchors :GlobalAnchors, sigmaRaw :Float64, sigmaUsed :Float64, sigmaUniform :Bool) -> (accums :Data, err :StepError);
  coherenceGPEReciprocal @35 (dt :Float32, globalAccums :Data, globalSigma :Float64, anchors :GlobalAnchors, rngSeed :UInt32) -> (localPotential :Data, reactionForce :Data, err :StepError);
  coherenceCommit @36 (dt :Float32, globalPot :Data, globalReaction :Data, globalSigma :Float64, anchors :GlobalAnchors, isPrimary :Bool) -> (err :StepError);
  projectSpatialWave @37 (globalParticles :Int32, globalSigma :Float64, anchors :GlobalAnchors) -> (err :StepError);
  gatherPilotWave @38 (dt :Float32) -> (summary :PilotSummary, err :StepError);
  applyPilotHealth @39 (pilot :PilotHealth) -> (err :StepError);
  measureHealthObserve @40 () -> (summary :SlabHealthSummary, err :StepError);
  finalizeStep @41 (acceptedDT :Float64, integ :IntegratorHealth, balanceResidual :Float64, isPrimary :Bool) -> (err :StepError);
  close @42 () -> (err :StepError);
  poissonGradStats @43 (dt :Float32) -> (gravity :GravitySummary, err :StepError);
  prepareRemapGravity @44 () -> (err :StepError);
  restoreHydroAfterRemapGravity @45 () -> (err :StepError);
}

interface NodeManager {
  listDevices @0 () -> (devices :List(DeviceInfo));
  spawnWorker @1 (deviceID :Int32, config :SlabConfig) -> (worker :Worker, peerAddr :Text, err :StepError);
}
