using UnityEngine;

namespace Roost.Unity
{
    // Unity 的 reachability 只反映网络类别。首次上线建立基线，后续恢复或切换类别各通知一次。
    internal struct ReachabilityMonitor
    {
        private NetworkReachability? previous;

        internal bool Poll()
        {
#if (UNITY_ANDROID || UNITY_IOS) && !UNITY_EDITOR
            return Observe(Application.internetReachability);
#else
            return false;
#endif
        }

        internal bool Observe(NetworkReachability current)
        {
            bool changed = previous.HasValue && previous.Value != current;
            if (current != NetworkReachability.NotReachable || previous.HasValue)
                previous = current;
            return changed && current != NetworkReachability.NotReachable;
        }
    }
}
