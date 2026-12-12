#ifndef ROOST_JOLT_BRIDGE_H
#define ROOST_JOLT_BRIDGE_H

#include <stdint.h>
#ifdef __cplusplus
extern "C" {
#endif

/* Internal C ABI. The Go wrapper validates dimensions, limits, motion types and
 * live SDK IDs, and never calls concurrently on the same world. No Go pointer
 * is retained. Positions are metres, quaternions xyzw, forces world-space N. */
typedef struct rj_world rj_world;
typedef struct { float x, y, z; } rj_vec;
typedef struct { float x, y, z, w; } rj_quat;
typedef struct { rj_vec pos; rj_quat rot; } rj_pose;
enum { RJ_OK = 0, RJ_CAPACITY = -1, RJ_FAILURE = -2 };

rj_world *rj_open(rj_vec gravity, int workers, int max_bodies);
void rj_close(rj_world *w);
int rj_add(rj_world *w, int motion, int shape, rj_pose p, rj_vec size, float mass, uint32_t *id);
/* Removes constraints incident on the body, removes and destroys it. Returns the number of constraints
   removed (0 for an unknown body, which is skipped), or RJ_FAILURE if the SDK threw. */
int rj_remove(rj_world *w, uint32_t id);
void rj_move(rj_world *w, uint32_t id, rj_pose p, float dt);
void rj_force(rj_world *w, uint32_t id, rj_vec force);
int rj_point(rj_world *w, uint32_t a, uint32_t b, int local, rj_vec anchor_a, rj_vec anchor_b);
/* Nonnegative EPhysicsUpdateError bitmask for a completed step. */
uint32_t rj_step(rj_world *w, float dt);
int rj_contact(const rj_world *w, uint32_t a, uint32_t b);
rj_pose rj_get_pose(const rj_world *w, uint32_t id);

#ifdef __cplusplus
}
#endif
#endif
