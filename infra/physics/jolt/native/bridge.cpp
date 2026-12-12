#include "bridge.h"
#include <Jolt/Jolt.h>
#include <Jolt/RegisterTypes.h>
#include <Jolt/Core/Factory.h>
#include <Jolt/Core/JobSystemSingleThreaded.h>
#include <Jolt/Core/JobSystemThreadPool.h>
#include <Jolt/Core/TempAllocator.h>
#include <Jolt/Physics/Body/BodyCreationSettings.h>
#include <Jolt/Physics/Collision/Shape/BoxShape.h>
#include <Jolt/Physics/Collision/Shape/CapsuleShape.h>
#include <Jolt/Physics/Collision/Shape/SphereShape.h>
#include <Jolt/Physics/Constraints/PointConstraint.h>
#include <Jolt/Physics/PhysicsSystem.h>

#include <algorithm>
#include <memory>
#include <mutex>
#include <vector>

using namespace JPH;
namespace {
// Factory/dispatch tables are process-wide. Keep registration alive across
// concurrent worlds, but never destroy it until the last SDK object is gone.
std::mutex registry_mutex;
unsigned registry_users = 0;
struct Registration {
    Registration() {
        std::lock_guard<std::mutex> lock(registry_mutex);
        if (!registry_users) {
            RegisterDefaultAllocator();
            Factory::sInstance = new Factory();
            try { RegisterTypes(); }
            catch (...) { reset(); throw; }
        }
        ++registry_users;
    }
    ~Registration() {
        std::lock_guard<std::mutex> lock(registry_mutex);
        if (--registry_users == 0) reset();
    }
    static void reset() {
        UnregisterTypes();
        delete Factory::sInstance;
        Factory::sInstance = nullptr;
    }
};

constexpr ObjectLayer stationary = 0, moving = 1;
struct Layers final : BroadPhaseLayerInterface, ObjectLayerPairFilter, ObjectVsBroadPhaseLayerFilter {
    uint GetNumBroadPhaseLayers() const override { return 2; }
    BroadPhaseLayer GetBroadPhaseLayer(ObjectLayer layer) const override { return BroadPhaseLayer(uint8(layer)); }
    bool ShouldCollide(ObjectLayer a, ObjectLayer b) const override { return a == moving || b == moving; }
    bool ShouldCollide(ObjectLayer a, BroadPhaseLayer b) const override { return ShouldCollide(a, b.GetValue()); }
#if defined(JPH_EXTERNAL_PROFILE) || defined(JPH_PROFILE_ENABLED)
    const char *GetBroadPhaseLayerName(BroadPhaseLayer b) const override { return b.GetValue() ? "moving" : "stationary"; }
#endif
};

Vec3 vec(rj_vec v) { return Vec3(v.x, v.y, v.z); }
RVec3 pos(rj_vec v) { return RVec3(v.x, v.y, v.z); }
Quat rot(rj_quat q) { return Quat(q.x, q.y, q.z, q.w); }
}

struct rj_world {
    Registration registration; // Construct first, destruct last.
    Layers layers;
    TempAllocatorImplWithMallocFallback temp{1024 * 1024};
    std::unique_ptr<JobSystem> jobs;
    PhysicsSystem system;
    std::vector<BodyID> bodies;
    std::vector<Ref<TwoBodyConstraint>> constraints;
    bool stepped = false;

    rj_world(rj_vec gravity, int workers, int limit) {
        bodies.reserve(limit);
        constraints.reserve(4 * limit);
        if (workers == 0) {
            jobs = std::make_unique<JobSystemSingleThreaded>(cMaxPhysicsJobs);
        } else {
            auto pool = std::make_unique<JobSystemThreadPool>();
            pool->Init(cMaxPhysicsJobs, cMaxPhysicsBarriers, workers);
            jobs = std::move(pool);
        }
        // Limits bound cache sizes (not O(n²)); dense piles report capacity at Step.
        system.Init(limit, 2 * (workers + 1), std::max(128, 8 * limit),
                    std::max(128, 4 * limit), layers, layers, layers);
        system.SetGravity(vec(gravity));
    }
    ~rj_world() {
        for (auto &c : constraints) system.RemoveConstraint(c);
        constraints.clear();
        auto &bi = system.GetBodyInterface();
        for (BodyID id : bodies) { bi.RemoveBody(id); bi.DestroyBody(id); }
    }
};

extern "C" rj_world *rj_open(rj_vec gravity, int workers, int limit) {
    try { return new rj_world(gravity, workers, limit); }
    catch (...) { return nullptr; }
}
extern "C" void rj_close(rj_world *w) { delete w; }

extern "C" int rj_add(rj_world *w, int motion, int shape, rj_pose p, rj_vec size, float mass, uint32_t *id) {
    try {
        ShapeRefC s;
        switch (shape) {
        case 0: s = new BoxShape(vec(size), std::min(cDefaultConvexRadius, 0.5f * vec(size).ReduceMin())); break;
        case 1: s = new SphereShape(size.x); break;
        case 2: s = new CapsuleShape(size.y, size.x); break;
        default: return RJ_FAILURE;
        }
        auto m = static_cast<EMotionType>(motion);
        BodyCreationSettings settings(s, pos(p.pos), rot(p.rot), m, m == EMotionType::Static ? stationary : moving);
        settings.mCollideKinematicVsNonDynamic = m == EMotionType::Kinematic;
        // Sleeping bodies drop out of the SDK contact cache. Our last-step query
        // must remain meaningful for a tail at rest against a wall.
        settings.mAllowSleeping = false;
        if (m == EMotionType::Dynamic && mass > 0) {
            settings.mOverrideMassProperties = EOverrideMassProperties::CalculateInertia;
            settings.mMassPropertiesOverride.mMass = mass;
        }
        BodyID sdk_id = w->system.GetBodyInterface().CreateAndAddBody(settings,
            m == EMotionType::Static ? EActivation::DontActivate : EActivation::Activate);
        if (sdk_id.IsInvalid()) return RJ_CAPACITY;
        w->bodies.push_back(sdk_id); // space reserved before any bodies exist
        *id = sdk_id.GetIndexAndSequenceNumber();
        return RJ_OK;
    } catch (...) { return RJ_FAILURE; }
}

// Returns the number of incident constraints removed, or RJ_FAILURE. The Go side
// checks IDs first; an unknown body is skipped rather than handed to the SDK.
extern "C" int rj_remove(rj_world *w, uint32_t id) {
    try {
        BodyID body(id);
        auto it = std::find(w->bodies.begin(), w->bodies.end(), body);
        if (it == w->bodies.end()) return 0;
        auto &constraints = w->constraints;
        auto before = constraints.size();
        constraints.erase(std::remove_if(constraints.begin(), constraints.end(), [&](auto &c) {
            if (c->GetBody1()->GetID() != body && c->GetBody2()->GetID() != body) return false;
            w->system.RemoveConstraint(c);
            return true;
        }), constraints.end());
        auto &bi = w->system.GetBodyInterface();
        bi.RemoveBody(body);
        bi.DestroyBody(body);
        w->bodies.erase(it);
        return static_cast<int>(before - constraints.size());
    } catch (...) { return RJ_FAILURE; }
}
extern "C" void rj_move(rj_world *w, uint32_t id, rj_pose p, float dt) {
    w->system.GetBodyInterface().MoveKinematic(BodyID(id), pos(p.pos), rot(p.rot), dt);
}
extern "C" void rj_force(rj_world *w, uint32_t id, rj_vec force) {
    w->system.GetBodyInterface().AddForce(BodyID(id), vec(force));
}
extern "C" int rj_point(rj_world *w, uint32_t a, uint32_t b, int local, rj_vec anchor_a, rj_vec anchor_b) {
    try {
        PointConstraintSettings settings;
        settings.mSpace = local ? EConstraintSpace::LocalToBodyCOM : EConstraintSpace::WorldSpace;
        settings.mPoint1 = pos(anchor_a);
        settings.mPoint2 = pos(anchor_b);
        auto &bi = w->system.GetBodyInterface();
        Ref<TwoBodyConstraint> c = bi.CreateConstraint(&settings, BodyID(a), BodyID(b));
        w->system.AddConstraint(c);
        w->constraints.push_back(c);
        bi.ActivateConstraint(c);
        return RJ_OK;
    } catch (...) { return RJ_FAILURE; }
}
extern "C" uint32_t rj_step(rj_world *w, float dt) {
    auto result = w->system.Update(dt, 1, &w->temp, w->jobs.get());
    w->stepped = true;
    return static_cast<uint32_t>(result);
}
extern "C" int rj_contact(const rj_world *w, uint32_t a, uint32_t b) {
    return w->stepped && a != b && w->system.WereBodiesInContact(BodyID(a), BodyID(b));
}
extern "C" rj_pose rj_get_pose(const rj_world *w, uint32_t id) {
    RVec3 p; Quat q;
    w->system.GetBodyInterface().GetPositionAndRotation(BodyID(id), p, q);
    return {{float(p.GetX()), float(p.GetY()), float(p.GetZ())}, {q.GetX(), q.GetY(), q.GetZ(), q.GetW()}};
}
