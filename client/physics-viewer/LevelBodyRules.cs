using System.IO;

namespace Roost.PhysicsViewer
{
    // 与 Go physx.Body.MotionType 一致：未显式指定 Motion 时，Box 静态，Sphere/Capsule 动态。
    public static class LevelBodyRules
    {
        public static bool IsDynamic(int shape,int motion) => motion==2 || (motion==0 && (shape==1 || shape==2));

        public static void ValidateCapsuleRotation(int shape,int motion,bool freeRotation)
        {
            if(freeRotation && (shape!=1 || !IsDynamic(shape,motion)))
                throw new InvalidDataException("Free rotation requires a dynamic capsule");
        }
    }
}
