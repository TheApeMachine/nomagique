#ifndef MF_COUPLED_API_H
#define MF_COUPLED_API_H
#include "physics_v2_types.h"
#ifdef __cplusplus
extern "C" {
#endif
bool manifold_pic_deposit_dual(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,unsigned,const MFHydroParamsV2*);
bool manifold_pic_gather_dual(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,unsigned,const MFHydroParamsV2*);
bool manifold_hydro_export_dual(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,const MFHydroParamsV2*);
bool manifold_hydro_budget(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,const MFHydroParamsV2*);
bool manifold_periodic_poisson(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,const MFHydroParamsV2*,float);
bool manifold_gravity_kick(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,const MFHydroParamsV2*);
bool manifold_phase_copy_ledger(ManifoldContext*,ManifoldBuffer*,unsigned);
bool manifold_coherence_copy_ledger(ManifoldContext*,ManifoldBuffer*,unsigned);
bool manifold_pic_deposit_material(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,unsigned,const MFHydroParamsV2*);
bool manifold_pic_remap_conservative(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,unsigned,const MFHydroParamsV2*,float,float,unsigned,float);
bool manifold_pilot_checked(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,unsigned,const MFHydroParamsV2*,float,float,float);
bool manifold_contact_hash_kick(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,const MFHydroParamsV2*,const MFContactParamsV2*,unsigned);
bool manifold_gravity_compatible(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,const MFHydroParamsV2*);
bool manifold_coherence_reciprocal(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,unsigned,unsigned,unsigned,float,float,const MFHydroParamsV2*);
bool manifold_coherence_reciprocal_batch(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer* const*,ManifoldBuffer* const*,ManifoldBuffer* const*,ManifoldBuffer* const*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer* const*,ManifoldBuffer*,ManifoldBuffer* const*,ManifoldBuffer*,unsigned,unsigned,unsigned,unsigned,float,float,const MFHydroParamsV2*);
bool manifold_pilot_checked_time(ManifoldContext*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,ManifoldBuffer*,unsigned,const MFHydroParamsV2*,float,float,float);
bool manifold_hydro_budget_slab(ManifoldContext*,ManifoldBuffer* initial,ManifoldBuffer* stage,ManifoldBuffer* out,ManifoldBuffer* flags,const MFHydroParamsV2*,unsigned x_begin,unsigned x_end);
bool manifold_gravity_compatible_slab(ManifoldContext*,ManifoldBuffer* flux_initial,ManifoldBuffer* flux_stage,ManifoldBuffer* state,ManifoldBuffer* phi0,ManifoldBuffer* phi1,ManifoldBuffer* kick_work,ManifoldBuffer* out,ManifoldBuffer* flags,const MFHydroParamsV2*,unsigned x_begin,unsigned x_end);
bool manifold_gravity_kick_slab(ManifoldContext*,ManifoldBuffer* state,ManifoldBuffer* acceleration,ManifoldBuffer* flags,const MFHydroParamsV2*,unsigned x_begin,unsigned x_end);
bool manifold_poisson_init_slab(ManifoldContext*,ManifoldBuffer* state_padded,ManifoldBuffer* spectrum,ManifoldBuffer* flags,const MFHydroParamsV2* interior,float G,unsigned halo);
bool manifold_poisson_axis(ManifoldContext*,ManifoldBuffer* spectrum,ManifoldBuffer* flags,const MFHydroParamsV2* params,unsigned axis,int sign);
bool manifold_poisson_spectral_pencils(ManifoldContext*,ManifoldBuffer* spectrum,ManifoldBuffer* flags,unsigned nx_global,unsigned ny_global,unsigned nz_global,float dx,unsigned yz_begin,unsigned yz_count);
bool manifold_poisson_export_slab(ManifoldContext*,ManifoldBuffer* spectrum,ManifoldBuffer* phi_padded,ManifoldBuffer* flags,const MFHydroParamsV2* interior,unsigned halo);
bool manifold_poisson_grad_slab(ManifoldContext*,ManifoldBuffer* phi_padded,ManifoldBuffer* acceleration,ManifoldBuffer* flags,const MFHydroParamsV2* padded,unsigned x_begin,unsigned x_end);
bool manifold_project_modes_slab(ManifoldContext*,ManifoldBuffer* mode_real,ManifoldBuffer* mode_imag,ManifoldBuffer* anchor_pos,ManifoldBuffer* anchor_weight,ManifoldBuffer* psi_re,ManifoldBuffer* psi_im,unsigned anchors_per_mode,unsigned num_modes,unsigned x_offset,unsigned nx_local,unsigned nx_global,unsigned ny,unsigned nz,unsigned halo,float dx,float sigma);
bool manifold_remap_slab_rows(ManifoldContext*,ManifoldBuffer* state,ManifoldBuffer* pos,ManifoldBuffer* columns,ManifoldBuffer* rows,ManifoldBuffer* cell_flags,ManifoldBuffer* active,unsigned active_count,unsigned np,const MFHydroParamsV2* padded,unsigned x_offset,unsigned halo,unsigned nx_global,float width,float mass_scale);
bool manifold_remap_slab_col_partial(ManifoldContext*,ManifoldBuffer* state,ManifoldBuffer* pos,ManifoldBuffer* rows,ManifoldBuffer* partial_out,ManifoldBuffer* peak_vel_out,ManifoldBuffer* flags,ManifoldBuffer* active,unsigned active_count,unsigned np,const MFHydroParamsV2* padded,unsigned x_offset,unsigned halo,unsigned nx_global,float width,float mass_scale);
bool manifold_remap_slab_residual(ManifoldContext*,ManifoldBuffer* state,ManifoldBuffer* pos,ManifoldBuffer* rows,ManifoldBuffer* columns,ManifoldBuffer* residual,ManifoldBuffer* cell_flags,ManifoldBuffer* active,unsigned active_count,unsigned np,const MFHydroParamsV2* padded,unsigned x_offset,unsigned halo,unsigned nx_global,float width,float mass_scale,float* worst_out);
bool manifold_remap_slab_moments1(ManifoldContext*,ManifoldBuffer* state,ManifoldBuffer* pos,ManifoldBuffer* rows,ManifoldBuffer* ls_global,ManifoldBuffer* ref_vel,ManifoldBuffer* out_moments,ManifoldBuffer* flags,ManifoldBuffer* active,unsigned active_count,unsigned np,const MFHydroParamsV2* padded,unsigned x_offset,unsigned halo,unsigned nx_global,float width,float mass_scale);
bool manifold_remap_slab_moments2(ManifoldContext*,ManifoldBuffer* state,ManifoldBuffer* pos,ManifoldBuffer* rows,ManifoldBuffer* ls_global,ManifoldBuffer* ref_vel,ManifoldBuffer* delta_vel,ManifoldBuffer* phi0,ManifoldBuffer* phi1,ManifoldBuffer* at_particle,ManifoldBuffer* out_var_work,ManifoldBuffer* flags,ManifoldBuffer* active,unsigned active_count,unsigned np,const MFHydroParamsV2* padded,unsigned x_offset,unsigned halo,unsigned nx_global,float width,float mass_scale,unsigned gravity_enabled);
bool manifold_gravity_remap_phi_sample(ManifoldContext*,ManifoldBuffer* pos_local,ManifoldBuffer* phi0,ManifoldBuffer* phi1,ManifoldBuffer* at_particle_out,ManifoldBuffer* flags,unsigned np,const MFHydroParamsV2* padded);
#ifdef __cplusplus
}
#endif
#endif
