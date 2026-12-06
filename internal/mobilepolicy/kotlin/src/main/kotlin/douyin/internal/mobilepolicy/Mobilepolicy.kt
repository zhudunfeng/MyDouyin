package douyin.internal.mobilepolicy

import android.security.NetworkSecurityPolicy

// makePolicy 创建当前应用的网络策略读取器。
fun makePolicy(): Policy = AndroidPolicy()

// AndroidPolicy 通过系统 API 验证最终合并后的应用网络安全配置。
private class AndroidPolicy : Policy {
    // cleartextPermitted 返回指定主机的明文连接权限。
    override fun cleartextPermitted(host: String): Boolean =
        NetworkSecurityPolicy.getInstance().isCleartextTrafficPermitted(host)
}
