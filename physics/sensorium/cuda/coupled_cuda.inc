#include "coupled_kernels.cuh"
#include "../shared/coupled_core.h"
#include "../shared/conservative_remap.h"
#include "../shared/pilot_checked.h"
#include "../shared/pilot_temporal.h"
#include "../shared/contact_hash.h"
#include "../shared/gravity_compatible.h"
#include "../shared/reciprocal_coherence.h"
#define MC_UINT_ADD(p,v) atomicAdd(p,v)
namespace sensorium::kernels {
#define MC_NATIVE_ADD(p,v) atomicAdd(p,v)
#define MC_NULL_ACCEL nullptr
#define MC_DEVICE
#define MC_DEVICE_BARRIER() __syncthreads()
__global__ void mc_pic_deposit(
 const float* pos,
 const float* vel,
 const float* mass,
 const float* heat,
 float* out,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
#define MC_ADD(p,v) MC_NATIVE_ADD(p,v)
#include "../shared/coupled_scatter.inc"
#undef MC_ADD
}

__global__ void mc_pic_gather(
 const float* pos,
 const float* mass,
 float* pos_out,
 float* vel_out,
 float* heat_out,
 const MFHydroStateV2* state,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
#include "../shared/coupled_gather.inc"
}

__global__ void mc_hydro_export(
 const MFHydroStateV2* state,
 float* rho,
 float* mom,
 float* thermal,
 unsigned* status,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
MFPrimitive v=mf_primitive(state[gid],p);status[gid]=v.status;if(v.status)return;
unsigned j=mc_display_index(gid,p);rho[j]=state[gid].q[0];thermal[j]=v.thermal;
for(unsigned a=0;a<3;++a)mom[3*j+a]=state[gid].q[1+a];
}

__global__ void mc_hydro_budget(
 const MFHydroStateV2* initial,
 const MFHydroStateV2* stage,
 float* ledger,
 unsigned* status,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
MFRhs a=mf_hydro_rhs(initial,MC_NULL_ACCEL,gid,p),b=mf_hydro_rhs(stage,MC_NULL_ACCEL,gid,p);
status[gid]=a.status?a.status:b.status;if(status[gid])return;
ledger[2*gid]=.5f*p.dt*(a.viscous_heating+b.viscous_heating);
ledger[2*gid+1]=.5f*p.dt*(a.conductive_source+b.conductive_source);
}

__global__ void mc_poisson_init(
 const MFHydroStateV2* state,
 MRComplex* field,
 unsigned* status,
 MFHydroParamsV2 p,
 float G) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
float v=12.5663706143591729538f*G*state[gid].q[0];
status[gid]=(!MF_FINITE(v)||state[gid].q[0]<0)?MF_PHYSICS_BAD_STATE:0;
field[gid]={v,0};
}

__global__ void mc_poisson_spectral(
 MRComplex* field,
 unsigned* status,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
if(gid==0){field[gid]={0,0};return;}
float lambda=mc_poisson_eigenvalue(gid,p);field[gid]=mr_scale(field[gid],1/lambda);
if(!MF_FINITE(field[gid].r)||!MF_FINITE(field[gid].i))status[gid]=MF_PHYSICS_BAD_STATE;
}

__global__ void mc_poisson_export(
 const MRComplex* field,
 float* potential,
 float* acceleration,
 unsigned* status,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
potential[mc_display_index(gid,p)]=field[gid].r;
if(!MF_FINITE(field[gid].r)||!MF_FINITE(field[gid].i))status[gid]=MF_PHYSICS_BAD_STATE;
for(unsigned a=0;a<3;++a){
 float g=-(field[mf_hneighbor(gid,a,+1,p)].r-field[mf_hneighbor(gid,a,-1,p)].r)/(2*p.dx);
 acceleration[3*gid+a]=g;if(!MF_FINITE(g))status[gid]=MF_PHYSICS_BAD_STATE;
}
}

__global__ void mc_gravity_kick(
 MFHydroStateV2* state,
 const float* acceleration,
 unsigned* status,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
MFStepResult r=mc_gravity_increment(state[gid],acceleration[3*gid],acceleration[3*gid+1],acceleration[3*gid+2],p.dt,p);
status[gid]=r.status;if(!r.status)state[gid]=r.state;
}

__global__ void mc_poisson_axis(
 MRComplex* field,
 MRComplex* work,
 MFHydroParamsV2 p,
 unsigned axis,
 int sign,
 unsigned workspace) {
unsigned lane=threadIdx.x,lanes=blockDim.x,line=blockIdx.x;
#define MC_MEM MC_DEVICE
#define MC_BARRIER() MC_DEVICE_BARRIER()
#define MC_TRANSFORM mr_transform_global
#include "../shared/coupled_poisson_axis.inc"
#undef MC_MEM
#undef MC_BARRIER
#undef MC_TRANSFORM
}

__global__ void mc_pic_deposit_material(
 const float* pos,
 const float* vel,
 const float* mass,
 const float* heat,
 const float* total,
 float* out,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
status[gid]=mc_particle_valid(pos,vel,mass[gid],heat[gid],gid);
if(status[gid]||!mf_finite_nonnegative(total[gid])){status[gid]=MF_PHYSICS_BAD_STATE;return;}
MFCIC sh=mc_cic(pos[3*gid],pos[3*gid+1],pos[3*gid+2],p);if(sh.status){status[gid]=sh.status;return;}
float inv=1/(p.dx*p.dx*p.dx),v[6]={mass[gid],mass[gid]*vel[3*gid],mass[gid]*vel[3*gid+1],mass[gid]*vel[3*gid+2],total[gid],heat[gid]};
for(unsigned a=0;a<6;++a)if(!MF_FINITE(v[a]*inv)){status[gid]=MF_PHYSICS_BAD_STATE;return;}
for(unsigned k=0;k<8;++k)for(unsigned a=0;a<6;++a)MC_NATIVE_ADD(&out[6*sh.index[k]+a],v[a]*(sh.weight[k]*inv));

}

__device__ inline MCLogSum mc_group_logsum(MCLogSum s){
MCReal maximum=s.count?s.maximum:MCReal{-3.402823466e38f,0};
for(unsigned offset=warpSize/2;offset;offset/=2){
 MCReal other={__shfl_xor_sync(0xffffffffu,maximum.hi,offset),__shfl_xor_sync(0xffffffffu,maximum.lo,offset)};
 if(mc_real_greater(other,maximum))maximum=other;
}
float total=s.count?s.sum*MR_EXP(mc_real_value(mc_real_sub(s.maximum,maximum))):0.f;
for(unsigned offset=warpSize/2;offset;offset/=2)total+=__shfl_xor_sync(0xffffffffu,total,offset);
return {maximum,total,0,1};
}
__device__ inline unsigned mc_group_winner_lane(unsigned lane,bool matched){
unsigned winner=matched?lane:1024u;
for(unsigned offset=warpSize/2;offset;offset/=2){
 unsigned other=__shfl_xor_sync(0xffffffffu,winner,offset);
 if(other<winner)winner=other;
}
return winner;
}

__global__ void mc_remap_rows(
 const MFHydroStateV2* state,
 const float* pos,
 const float* columns,
 float* rows,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 float width,
 float mass_scale) {
unsigned gid=(blockIdx.x*blockDim.x+threadIdx.x)/warpSize;
unsigned lane=threadIdx.x%warpSize,lanes=warpSize;
if(gid>=p.n)return;
if(lane==0)status[gid]=0;
if(state[gid].q[0]==0){if(lane==0){rows[2*gid]=0;rows[2*gid+1]=0;}return;}
MCLogSum s={};for(unsigned i=lane;i<particles;i+=lanes)mc_log_add(s,mc_real_add(mc_real_load(columns,i),{-mc_transport_cost(gid,pos,i,p,width),0}));
s=mc_group_logsum(s);
if(lane!=0)return;
float target=mc_row_mass(state[gid],p,mass_scale);
MCReal scale=mc_real_sub({MC_LOG(target),0},mc_log_total(s));
rows[2*gid]=scale.hi;rows[2*gid+1]=scale.lo;
if(!(target>0)||!MF_FINITE(scale.hi))status[gid]=MF_PHYSICS_BAD_STATE;

}

__global__ void mc_remap_columns(
 const MFHydroStateV2* state,
 const float* pos,
 const float* mass,
 const float* rows,
 float* columns,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 float width,
 const unsigned* active, unsigned active_count) {
unsigned gid=(blockIdx.x*blockDim.x+threadIdx.x)/warpSize;
unsigned lane=threadIdx.x%warpSize;
if(gid>=particles)return;
MCLogSum s={};
for(unsigned entry=lane;entry<active_count;entry+=warpSize){unsigned c=active[entry];mc_log_add(s,mc_remap_logweight(c,pos,gid,p,width,rows));}
s=mc_group_logsum(s);
MCReal maximum=s.maximum;float total=s.sum;
if(lane==0){
 MCReal scale=mc_real_sub({MC_LOG(mass[gid])-MC_LOG(total),0},maximum);
 columns[2*gid]=scale.hi;columns[2*gid+1]=scale.lo;
 status[gid]=(!(total>0)||!(mass[gid]>0)||!MF_FINITE(scale.hi))?MF_PHYSICS_BAD_STATE:0;
}

}

__global__ void mc_remap_residual(
 const MFHydroStateV2* state,
 const float* pos,
 const float* rows,
 const float* columns,
 float* residual,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 float width,
 float mass_scale) {
unsigned gid=(blockIdx.x*blockDim.x+threadIdx.x)/warpSize;
unsigned lane=threadIdx.x%warpSize,lanes=warpSize;
if(gid>=p.n)return;
if(lane==0){status[gid]=0;residual[gid]=0;}
if(state[gid].q[0]==0)return;
MCLogSum s={};for(unsigned i=lane;i<particles;i+=lanes)mc_log_add(s,mc_real_add(mc_real_load(columns,i),mc_remap_logweight(gid,pos,i,p,width,rows)));
s=mc_group_logsum(s);
if(lane!=0)return;
float ratio=MR_EXP(mc_real_value(mc_real_sub(mc_log_total(s),{MC_LOG(mc_row_mass(state[gid],p,mass_scale)),0})));
residual[gid]=mf_abs(ratio-1);if(!MF_FINITE(ratio))status[gid]=MF_PHYSICS_BAD_STATE;

}

__global__ void mc_remap_gather(
 const MFHydroStateV2* state,
 const float* pos,
 const float* mass,
 const float* rows,
 float* velocity,
 float* heat,
 float* total,
 float* mixing,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 float width,
 float mass_scale,
 const unsigned* active, unsigned active_count) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
status[gid]=0;MCLogSum ls={};unsigned reference=0;MCReal peak={-3.402823466e38f,0};
for(unsigned entry=0;entry<active_count;++entry){unsigned c=active[entry];MCReal z=mc_remap_logweight(c,pos,gid,p,width,rows);mc_log_add(ls,z);if(mc_real_greater(z,peak)){peak=z;reference=c;}}
if(!ls.count){status[gid]=MF_PHYSICS_BAD_STATE;return;}
float ref[3];for(unsigned a=0;a<3;++a)ref[a]=state[reference].q[a+1]/(state[reference].q[0]*mass_scale);
MCTransportMoments m={};
for(unsigned entry=0;entry<active_count;++entry){unsigned c=active[entry];
 float fraction=MR_EXP(mc_real_value(mc_real_sub(mc_remap_logweight(c,pos,gid,p,width,rows),ls.maximum)))/ls.sum;
 if(fraction==0)continue;
 MFPrimitive v=mf_primitive(state[c],p);if(v.status){status[gid]=v.status;return;}
 float r=state[c].q[0]*mass_scale;
 for(unsigned a=0;a<3;++a)mc_compensated_add(m.delta[a],m.correction[a],fraction*(state[c].q[a+1]/r-ref[a]));
 mc_compensated_add(m.thermal,m.correction[3],fraction*(v.thermal/r));
 mc_compensated_add(m.total,m.correction[4],fraction*(state[c].q[4]/r));
}
float out[3];for(unsigned a=0;a<3;++a)out[a]=ref[a]+m.delta[a];
for(unsigned entry=0;entry<active_count;++entry){unsigned c=active[entry];
 float fraction=MR_EXP(mc_real_value(mc_real_sub(mc_remap_logweight(c,pos,gid,p,width,rows),ls.maximum)))/ls.sum;
 if(fraction==0)continue;
 float v2=0;for(unsigned a=0;a<3;++a){float dv=(state[c].q[a+1]/(state[c].q[0]*mass_scale)-ref[a])-m.delta[a];v2+=dv*dv;}
 mc_compensated_add(m.variance,m.correction[5],.5f*fraction*v2);
}
float q=mass[gid]*(m.thermal+m.variance),e=mass[gid]*m.total;
if(!mf_finite_nonnegative(q)||!mf_finite_nonnegative(e)){status[gid]=MF_PHYSICS_NEGATIVE_UPDATE;return;}
for(unsigned a=0;a<3;++a)if(!MF_FINITE(out[a])){status[gid]=MF_PHYSICS_BAD_STATE;return;}
for(unsigned a=0;a<3;++a)velocity[3*gid+a]=out[a];heat[gid]=q;total[gid]=e;mixing[gid]=mass[gid]*m.variance;

}

__global__ void mc_pilot_checked_step(
 const float* pos,
 const float* mass,
 const float* prior,
 const float* re,
 const float* im,
 float* position,
 float* guide,
 float* report,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 float hbar,
 float tolerance,
 float maxcells) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
float x[3],old[3];for(unsigned a=0;a<3;++a){x[a]=pos[3*gid+a];old[a]=prior[3*gid+a];if(!MF_FINITE(old[a])){status[gid]=MF_PHYSICS_BAD_STATE;return;}}
auto v=mc_pilot_checked(re,im,x,old,mass[gid],hbar,p.dt,tolerance,maxcells,p);status[gid]=v.status;
if(v.status)return;
for(unsigned a=0;a<3;++a){position[3*gid+a]=v.x[a];guide[3*gid+a]=v.guide[a];}
report[4*gid]=v.density;report[4*gid+1]=v.error;report[4*gid+2]=v.pathcells;report[4*gid+3]=v.speed;

}

__global__ void mc_contact_pack(
 const float* pos,
 const float* vel,
 const float* mass,
 const float* heat,
 MFParticleStateV2* state,
 unsigned* cell,
 unsigned* count,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
status[gid]=mc_particle_valid(pos,vel,mass[gid],heat[gid],gid);if(status[gid])return;
MFParticleStateV2 v={};for(unsigned a=0;a<3;++a){v.x[a]=pos[3*gid+a];v.v[a]=vel[3*gid+a];}v.mass=mass[gid];v.heat=heat[gid];state[gid]=v;
auto sh=mc_cic(v.x[0],v.x[1],v.x[2],p);status[gid]=sh.status;if(sh.status)return;cell[gid]=sh.index[0];MC_UINT_ADD(&count[cell[gid]],1u);

}

__global__ void mc_contact_sort(
 const unsigned* cell,
 const unsigned* starts,
 unsigned* offset,
 unsigned* sorted,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
unsigned c=cell[gid];if(c>=p.n){status[gid]=MF_PHYSICS_BAD_STATE;return;}
unsigned dest=starts[c]+MC_UINT_ADD(&offset[c],1u);if(dest>=particles){status[gid]=MF_PHYSICS_BAD_STATE;return;}sorted[dest]=gid;

}

__global__ void mc_contact_hash_kick(
 const MFParticleStateV2* initial,
 const MFParticleStateV2* stage,
 const unsigned* starts,
 const unsigned* sorted,
 MFParticleStateV2* out,
 MFContactResultV2* diagnostic,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 MFContactParamsV2 contact,
 unsigned second,
 float max_speed) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
auto f=mc_contact_hash_evaluate(stage,starts,sorted,gid,contact,p,max_speed);diagnostic[gid]=f.result;
auto o=mc_contact_kick_state(initial[gid],stage[gid],f,second);status[gid]=o.status;if(!o.status)out[gid]=o.state;

}

__global__ void mc_contact_unpack(
 const MFParticleStateV2* state,
 float* vel,
 float* heat,
 unsigned particles,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
(void)p;if(gid>=particles)return;
for(unsigned a=0;a<3;++a)vel[3*gid+a]=state[gid].v[a];heat[gid]=state[gid].heat;

}

__global__ void mc_gravity_compatible(
 const MFHydroStateV2* flux_initial,
 const MFHydroStateV2* flux_stage,
 const MFHydroStateV2* state,
 const float* phi0,
 const float* phi1,
 const float* kick_work,
 MFHydroStateV2* out,
 unsigned* status,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
auto w=mc_gravity_flux_work(flux_initial,flux_stage,phi0,phi1,gid,p);status[gid]=w.status;if(w.status)return;
auto u=state[gid];u.q[4]+=w.density-kick_work[gid];u=mf_sync_aux(u,p);status[gid]=mf_primitive(u,p).status;
if(!status[gid])out[gid]=u;

}

__global__ void mc_gravity_remap(
 const MFHydroStateV2* state,
 const float* pos,
 const float* mass,
 const float* rows,
 const float* phi0,
 const float* phi1,
 float* energy,
 float* work,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 float width) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
auto w=mc_gravity_remap_work(state,pos,mass,rows,phi0,phi1,gid,width,p);status[gid]=w.status;if(w.status)return;
float next=energy[gid]+w.density;if(!mf_finite_nonnegative(next)){status[gid]=MF_PHYSICS_NEGATIVE_UPDATE;return;}
work[gid]=next-energy[gid];energy[gid]=next;

}

__global__ void mc_reciprocal_potential(
 const float* pos,
 const float* amplitude,
 const float* omega,
 const float* mode_omega,
 const float* linewidth,
 const unsigned* indices,
 const float* weights,
 float* potential,
 unsigned* status,
 unsigned particles,
 unsigned modes,
 unsigned anchors,
 float sigma,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=modes)return;
potential[gid]=mc_coherence_potential(pos,amplitude,omega,mode_omega,linewidth,indices,weights,gid,particles,anchors,sigma,p);
status[gid]=MF_FINITE(potential[gid])?0:MF_PHYSICS_BAD_STATE;

}

__global__ void mc_reciprocal_force(
 const float* pos,
 const float* amplitude,
 const float* omega,
 const float* mode_omega,
 const float* linewidth,
 const unsigned* indices,
 const float* weights,
 const float* occupation,
 float* force,
 unsigned* status,
 unsigned particles,
 unsigned modes,
 unsigned anchors,
 float sigma,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
status[gid]=0;
if(!mf_finite_nonnegative(amplitude[gid])){status[gid]=MF_PHYSICS_BAD_STATE;return;}
for(unsigned k=0;k<modes;++k){
 auto norm=mc_anchor_norm(indices,weights,k,particles,anchors);if(norm.status){status[gid]=norm.status;return;}
 float r=mc_resonance(omega[gid],mode_omega[k],linewidth[k]);
 if(!MF_FINITE(r)||!mf_finite_nonnegative(occupation[k])){status[gid]=MF_PHYSICS_BAD_STATE;return;}
 if(norm.weight==0)continue;
 for(unsigned a=0;a<anchors;++a){unsigned j=indices[k*anchors+a];if(j==0xffffffffu||j==gid||weights[k*anchors+a]==0)continue;
  auto pair=mc_coherence_pair(pos,gid,j,sigma,p);if(pair.status){status[gid]=pair.status;return;}
  float scale=occupation[k]*amplitude[gid]*r*(weights[k*anchors+a]/norm.weight);
  for(unsigned axis=0;axis<3;++axis){float value=scale*pair.gradient[axis];
   if(!MF_FINITE(value)){status[gid]=MF_PHYSICS_BAD_STATE;return;}
   MC_NATIVE_ADD(&force[3*gid+axis],value);MC_NATIVE_ADD(&force[3*j+axis],-value);
  }
 }
}

}

__global__ void mc_reciprocal_occupation(
 const float* old_re,
 const float* old_im,
 const float* ledger,
 float* occupation,
 unsigned* status,
 unsigned modes,
 float domega,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
(void)p;if(gid>=modes)return;
float r=old_re[gid],i=old_im[gid],cr=ledger[6*gid],ci=ledger[6*gid+1];
occupation[gid]=(.5f*domega)*(r*r+i*i+cr*cr+ci*ci);
status[gid]=mf_finite_nonnegative(occupation[gid])?0:MF_PHYSICS_BAD_STATE;

}

__global__ void mc_pilot_checked_time_step(
 const float* pos,
 const float* mass,
 const float* prior,
 const float* re0,
 const float* im0,
 const float* re1,
 const float* im1,
 float* position,
 float* guide,
 float* report,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 float hbar,
 float tolerance,
 float maxcells) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
float x[3],old[3];for(unsigned a=0;a<3;++a){x[a]=pos[3*gid+a];old[a]=prior[3*gid+a];if(!MF_FINITE(old[a])){status[gid]=MF_PHYSICS_BAD_STATE;return;}}
MCPilotField field={re0,im0,re1,im1};
auto out=mc_pilot_checked_time(field,x,old,mass[gid],hbar,p.dt,tolerance,maxcells,p);status[gid]=out.status;
if(out.status)return;
for(unsigned a=0;a<3;++a){position[3*gid+a]=out.x[a];guide[3*gid+a]=out.guide[a];}
report[4*gid]=out.density;report[4*gid+1]=out.error;report[4*gid+2]=out.pathcells;report[4*gid+3]=out.speed;

}

__global__ void mc_hydro_budget_slab(
 const MFHydroStateV2* initial,
 const MFHydroStateV2* stage,
 float* ledger,
 unsigned* status,
 MFHydroParamsV2 p,
 unsigned cell_begin,
 unsigned cell_end) {
unsigned gid=cell_begin+blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=cell_end||gid>=p.n)return;
MFRhs a=mf_hydro_rhs(initial,MC_NULL_ACCEL,gid,p),b=mf_hydro_rhs(stage,MC_NULL_ACCEL,gid,p);
status[gid]=a.status?a.status:b.status;if(status[gid])return;
ledger[2*gid]=.5f*p.dt*(a.viscous_heating+b.viscous_heating);
ledger[2*gid+1]=.5f*p.dt*(a.conductive_source+b.conductive_source);
}

__global__ void mc_gravity_compatible_slab(
 const MFHydroStateV2* flux_initial,
 const MFHydroStateV2* flux_stage,
 const MFHydroStateV2* state,
 const float* phi0,
 const float* phi1,
 const float* kick_work,
 MFHydroStateV2* out,
 unsigned* status,
 MFHydroParamsV2 p,
 unsigned cell_begin,
 unsigned cell_end) {
unsigned gid=cell_begin+blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=cell_end||gid>=p.n)return;
auto w=mc_gravity_flux_work_zfast(flux_initial,flux_stage,phi0,phi1,gid,p);status[gid]=w.status;if(w.status)return;
auto u=state[gid];u.q[4]+=w.density-kick_work[gid];u=mf_sync_aux(u,p);status[gid]=mf_primitive(u,p).status;
if(!status[gid])out[gid]=u;
}

__global__ void mc_gravity_kick_slab(
 MFHydroStateV2* state,
 const float* acceleration,
 unsigned* status,
 MFHydroParamsV2 p,
 unsigned cell_begin,
 unsigned cell_end) {
unsigned gid=cell_begin+blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=cell_end||gid>=p.n)return;
MFStepResult r=mc_gravity_increment(state[gid],acceleration[3*gid],acceleration[3*gid+1],acceleration[3*gid+2],p.dt,p);
status[gid]=r.status;if(!r.status)state[gid]=r.state;
}

__global__ void mc_poisson_init_slab(
 const MFHydroStateV2* state,
 MRComplex* field,
 unsigned* status,
 MFHydroParamsV2 p,
 float G,
 unsigned halo) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
unsigned src=gid+halo*p.ny*p.nz;
float v=12.5663706143591729538f*G*state[src].q[0];
status[gid]=(!MF_FINITE(v)||state[src].q[0]<0)?MF_PHYSICS_BAD_STATE:0;
field[gid]={v,0};
}

__global__ void mc_poisson_spectral_pencils(
 MRComplex* field,
 unsigned* status,
 unsigned nx_global,
 unsigned ny_global,
 unsigned nz_global,
 float dx,
 unsigned yz_begin,
 unsigned yz_count) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
unsigned total=nx_global*yz_count;
if(gid>=total)return;
unsigned kx=gid/yz_count,local_yz=gid%yz_count,global_yz=yz_begin+local_yz;
unsigned ky=global_yz/nz_global,kz=global_yz%nz_global;
if(kx==0&&ky==0&&kz==0){field[gid]={0,0};return;}
float s0=MF_SIN(3.14159265358979323846f*float(kx)/float(nx_global));
float s1=MF_SIN(3.14159265358979323846f*float(ky)/float(ny_global));
float s2=MF_SIN(3.14159265358979323846f*float(kz)/float(nz_global));
float lambda=-4.0f*(s0*s0+s1*s1+s2*s2)/(dx*dx);
field[gid]=mr_scale(field[gid],1.0f/lambda);
if(!MF_FINITE(field[gid].r)||!MF_FINITE(field[gid].i))status[gid]=MF_PHYSICS_BAD_STATE;
}

__global__ void mc_poisson_export_slab(
 const MRComplex* field,
 float* phi_padded,
 unsigned* status,
 MFHydroParamsV2 p,
 unsigned halo) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=p.n)return;
unsigned dst=gid+halo*p.ny*p.nz;
phi_padded[dst]=field[gid].r;
status[gid]=(!MF_FINITE(field[gid].r)||!MF_FINITE(field[gid].i))?MF_PHYSICS_BAD_STATE:0;
}

__global__ void mc_poisson_grad_slab(
 const float* phi_padded,
 float* acceleration,
 unsigned* status,
 MFHydroParamsV2 p,
 unsigned cell_begin,
 unsigned cell_end) {
unsigned gid=cell_begin+blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=cell_end||gid>=p.n)return;
if(!MF_FINITE(phi_padded[gid])){status[gid]=MF_PHYSICS_BAD_STATE;return;}
status[gid]=0;
for(unsigned a=0;a<3;++a){
 float g=-(phi_padded[mf_hneighbor(gid,a,+1,p)]-phi_padded[mf_hneighbor(gid,a,-1,p)])/(2*p.dx);
 acceleration[3*gid+a]=g;if(!MF_FINITE(g))status[gid]=MF_PHYSICS_BAD_STATE;
}
}

__global__ void mc_project_modes_slab(
 const float* mode_real,
 const float* mode_imag,
 const float* anchor_pos,
 const float* anchor_weight,
 float* psi_re,
 float* psi_im,
 unsigned num_modes,
 unsigned anchors_per_mode,
 unsigned x_offset,
 unsigned nx_local,
 unsigned nx_global,
 unsigned ny,
 unsigned nz,
 unsigned halo,
 float dx,
 float sigma) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
unsigned cells=nx_local*ny*nz;
if(gid>=cells)return;
unsigned lx=gid/(ny*nz),cy=(gid/nz)%ny,cz=gid%nz;
unsigned coords[3]={x_offset+lx,cy,cz},dims[3]={nx_global,ny,nz};
float real=0,imaginary=0;
for(unsigned mode=0;mode<num_modes;++mode){
 float weighted=0,weight_sum=0;
 for(unsigned slot=0;slot<anchors_per_mode;++slot){
  unsigned offset=mode*anchors_per_mode+slot;
  float weight=anchor_weight[offset];
  if(weight==0)continue;
  float overlap=1;
  for(unsigned axis=0;axis<3;++axis){
   float dist=float(coords[axis])*dx-anchor_pos[3*offset+axis];
   overlap*=mc_periodic_gaussian(dist,float(dims[axis])*dx,sigma);
  }
  weighted+=weight*overlap;weight_sum+=weight;
 }
 if(weight_sum==0)continue;
 float overlap=weighted/weight_sum;
 real+=mode_real[mode]*overlap;imaginary+=mode_imag[mode]*overlap;
}
unsigned dst=(halo+lx)*ny*nz+cy*nz+cz;
psi_re[dst]=real;psi_im[dst]=imaginary;
}

__global__ void mc_remap_slab_rows(
 const MFHydroStateV2* state,
 const float* pos,
 const float* columns,
 float* rows,
 unsigned* status,
 const unsigned* active,
 unsigned active_count,
 unsigned particles,
 MFHydroParamsV2 p,
 unsigned x_offset,
 unsigned halo,
 unsigned nx_global,
 float width,
 float mass_scale) {
unsigned entry=(blockIdx.x*blockDim.x+threadIdx.x)/warpSize;
unsigned lane=threadIdx.x%warpSize,lanes=warpSize;
if(entry>=active_count)return;
unsigned gid=active[entry];
if(lane==0)status[gid]=0;
if(state[gid].q[0]==0){if(lane==0){rows[2*gid]=0;rows[2*gid+1]=0;}return;}
MCLogSum s={};for(unsigned i=lane;i<particles;i+=lanes)mc_log_add(s,mc_real_add(mc_real_load(columns,i),{-mc_transport_cost_slab(gid,x_offset,halo,nx_global,pos,i,p,width),0}));
s=mc_group_logsum(s);
if(lane!=0)return;
float target=mc_row_mass(state[gid],p,mass_scale);
MCReal scale=mc_real_sub({MC_LOG(target),0},mc_log_total(s));
rows[2*gid]=scale.hi;rows[2*gid+1]=scale.lo;
if(!(target>0)||!MF_FINITE(scale.hi))status[gid]=MF_PHYSICS_BAD_STATE;
}

__global__ void mc_remap_slab_col_partial(
 const MFHydroStateV2* state,
 const float* pos,
 const float* rows,
 float* partial,
 float* peak_vel,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 unsigned x_offset,
 unsigned halo,
 unsigned nx_global,
 float width,
 float mass_scale,
 const unsigned* active,
 unsigned active_count) {
unsigned gid=(blockIdx.x*blockDim.x+threadIdx.x)/warpSize;
unsigned lane=threadIdx.x%warpSize,lanes=warpSize;
if(gid>=particles)return;
if(active_count==0){
 if(lane==0){
  partial[4*gid]=0;partial[4*gid+1]=0;partial[4*gid+2]=0;partial[4*gid+3]=0;
  for(unsigned a=0;a<3;++a)peak_vel[3*gid+a]=0;
  status[gid]=0;
 }
 return;
}
MCLogSum s={};bool has_best=false;MCReal best_z={-3.402823466e38f,0};unsigned best_c=0;
for(unsigned entry=lane;entry<active_count;entry+=lanes){
 unsigned c=active[entry];
 MCReal z=mc_remap_logweight_slab(c,x_offset,halo,nx_global,pos,gid,p,width,rows);
 mc_log_add(s,z);
 if(!has_best||mc_real_greater(z,best_z)){has_best=true;best_z=z;best_c=c;}
}
MCLogSum red=mc_group_logsum(s);
unsigned winner=mc_group_winner_lane(lane,has_best&&best_z.hi==red.maximum.hi&&best_z.lo==red.maximum.lo);
if(lane==winner){
 float r=state[best_c].q[0]*mass_scale;
 for(unsigned a=0;a<3;++a)peak_vel[3*gid+a]=state[best_c].q[a+1]/r;
}
if(lane==0){
 partial[4*gid]=red.maximum.hi;partial[4*gid+1]=red.maximum.lo;partial[4*gid+2]=red.sum;partial[4*gid+3]=float(active_count);
 status[gid]=(!(red.sum>0)||!MF_FINITE(red.maximum.hi)||!MF_FINITE(red.sum))?MF_PHYSICS_BAD_STATE:0;
}
}

__global__ void mc_remap_slab_residual(
 const MFHydroStateV2* state,
 const float* pos,
 const float* rows,
 const float* columns,
 float* residual,
 unsigned* status,
 const unsigned* active,
 unsigned active_count,
 unsigned particles,
 MFHydroParamsV2 p,
 unsigned x_offset,
 unsigned halo,
 unsigned nx_global,
 float width,
 float mass_scale) {
unsigned entry=(blockIdx.x*blockDim.x+threadIdx.x)/warpSize;
unsigned lane=threadIdx.x%warpSize,lanes=warpSize;
if(entry>=active_count)return;
unsigned gid=active[entry];
if(lane==0){status[gid]=0;residual[gid]=0;}
if(state[gid].q[0]==0)return;
MCLogSum s={};for(unsigned i=lane;i<particles;i+=lanes)mc_log_add(s,mc_real_add(mc_real_load(columns,i),mc_remap_logweight_slab(gid,x_offset,halo,nx_global,pos,i,p,width,rows)));
s=mc_group_logsum(s);
if(lane!=0)return;
float ratio=MR_EXP(mc_real_value(mc_real_sub(mc_log_total(s),{MC_LOG(mc_row_mass(state[gid],p,mass_scale)),0})));
residual[gid]=mf_abs(ratio-1);if(!MF_FINITE(ratio))status[gid]=MF_PHYSICS_BAD_STATE;
}

__global__ void mc_remap_slab_moments1(
 const MFHydroStateV2* state,
 const float* pos,
 const float* rows,
 const float* ls_global,
 const float* ref_vel,
 float* out_moments,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 unsigned x_offset,
 unsigned halo,
 unsigned nx_global,
 float width,
 float mass_scale,
 const unsigned* active,
 unsigned active_count) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
status[gid]=0;
if(active_count==0){for(unsigned k=0;k<5;++k)out_moments[5*gid+k]=0;return;}
MCReal max_z={ls_global[4*gid],ls_global[4*gid+1]};float ls_sum=ls_global[4*gid+2];
if(!(ls_sum>0)||!MF_FINITE(max_z.hi)){status[gid]=MF_PHYSICS_BAD_STATE;return;}
float ref[3];for(unsigned a=0;a<3;++a)ref[a]=ref_vel[3*gid+a];
MCTransportMoments m={};
for(unsigned entry=0;entry<active_count;++entry){
 unsigned c=active[entry];
 float fraction=MR_EXP(mc_real_value(mc_real_sub(mc_remap_logweight_slab(c,x_offset,halo,nx_global,pos,gid,p,width,rows),max_z)))/ls_sum;
 if(fraction==0)continue;
 MFPrimitive v=mf_primitive(state[c],p);if(v.status){status[gid]=v.status;return;}
 float r=state[c].q[0]*mass_scale;
 for(unsigned a=0;a<3;++a)mc_compensated_add(m.delta[a],m.correction[a],fraction*(state[c].q[a+1]/r-ref[a]));
 mc_compensated_add(m.thermal,m.correction[3],fraction*(v.thermal/r));
 mc_compensated_add(m.total,m.correction[4],fraction*(state[c].q[4]/r));
}
for(unsigned a=0;a<3;++a){if(!MF_FINITE(m.delta[a])){status[gid]=MF_PHYSICS_BAD_STATE;return;}out_moments[5*gid+a]=m.delta[a];}
if(!MF_FINITE(m.thermal)||!MF_FINITE(m.total)){status[gid]=MF_PHYSICS_BAD_STATE;return;}
out_moments[5*gid+3]=m.thermal;out_moments[5*gid+4]=m.total;
}

__global__ void mc_remap_slab_moments2(
 const MFHydroStateV2* state,
 const float* pos,
 const float* rows,
 const float* ls_global,
 const float* ref_vel,
 const float* delta_vel,
 const float* phi0,
 const float* phi1,
 const float* at_particle,
 float* out_var_work,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p,
 unsigned x_offset,
 unsigned halo,
 unsigned nx_global,
 float width,
 float mass_scale,
 unsigned gravity_enabled,
 const unsigned* active,
 unsigned active_count) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
status[gid]=0;
if(active_count==0){out_var_work[2*gid]=0;out_var_work[2*gid+1]=0;return;}
MCReal max_z={ls_global[4*gid],ls_global[4*gid+1]};float ls_sum=ls_global[4*gid+2];
if(!(ls_sum>0)||!MF_FINITE(max_z.hi)){status[gid]=MF_PHYSICS_BAD_STATE;return;}
float ref[3],dvel[3];for(unsigned a=0;a<3;++a){ref[a]=ref_vel[3*gid+a];dvel[a]=delta_vel[3*gid+a];}
float variance=0,corr=0,gwork=0,gcorr=0;
float p_phi=gravity_enabled?at_particle[gid]:0.f;
for(unsigned entry=0;entry<active_count;++entry){
 unsigned c=active[entry];
 float fraction=MR_EXP(mc_real_value(mc_real_sub(mc_remap_logweight_slab(c,x_offset,halo,nx_global,pos,gid,p,width,rows),max_z)))/ls_sum;
 if(fraction==0)continue;
 float r=state[c].q[0]*mass_scale;
 float v2=0;for(unsigned a=0;a<3;++a){float dv=(state[c].q[a+1]/r-ref[a])-dvel[a];v2+=dv*dv;}
 mc_compensated_add(variance,corr,.5f*fraction*v2);
 if(gravity_enabled)mc_compensated_add(gwork,gcorr,fraction*(mc_phi_average_zfast(phi0,phi1,c)-p_phi));
}
if(!MF_FINITE(variance)||(gravity_enabled&&!MF_FINITE(gwork))){status[gid]=MF_PHYSICS_BAD_STATE;return;}
out_var_work[2*gid]=variance;out_var_work[2*gid+1]=gwork;
}

__global__ void mc_gravity_remap_phi_sample(
 const float* pos,
 const float* phi0,
 const float* phi1,
 float* at_particle,
 unsigned* status,
 unsigned particles,
 MFHydroParamsV2 p) {
unsigned gid=blockIdx.x*blockDim.x+threadIdx.x;
if(gid>=particles)return;
auto shape=mc_cic(pos[3*gid],pos[3*gid+1],pos[3*gid+2],p);status[gid]=shape.status;if(shape.status)return;
float val=0;for(unsigned k=0;k<8;++k)val+=shape.weight[k]*mc_phi_average_zfast(phi0,phi1,shape.index[k]);
at_particle[gid]=val;if(!MF_FINITE(val))status[gid]=MF_PHYSICS_BAD_STATE;
}

#undef MC_NULL_ACCEL
#undef MC_NATIVE_ADD
#undef MC_DEVICE
#undef MC_DEVICE_BARRIER
}