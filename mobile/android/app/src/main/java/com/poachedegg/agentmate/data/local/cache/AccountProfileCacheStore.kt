package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.model.User

/**
 * 缓存的账号资料（离线兜底展示用）：抽屉底部账号行、设置页与资料页头部在
 * 断网时据此渲染昵称与头像，不再退回通用占位。
 */
data class CachedAccountProfile(
    val userId: String,
    val email: String,
    val nickname: String,
    val avatarFileId: String?,
    /** 最后一次换取的头像预签名地址；从未拿到过（无头像或换取失败）为 null */
    val avatarUrl: String?,
) {
    /**
     * 重建展示用的领域模型。role / mustChangePassword 不入缓存（这几处界面
     * 用不到），给中性缺省——重建结果只用于渲染，不参与权限判定。
     */
    fun toUser(): User = User(
        id = userId,
        email = email,
        nickname = nickname,
        avatarFileId = avatarFileId,
        role = "",
    )
}

/**
 * 账号资料的离线缓存门面：仓库层在在线成功后写穿（[UserRepository] 的
 * getCurrentUser / fetchAvatarUrl），界面层在拉取失败时读取兜底。与对话缓存
 * 同库（agentmate_cache，备份规则按库排除）、同失效时机（登出 / 注销 / 设备
 * 被下线时 [clear]）。读写失败一律吞掉：缓存只服务离线兜底，绝不拖垮在线路径。
 */
interface AccountProfileCacheStore {

    /**
     * 在线拿到资料后写穿（覆盖写）。行键取响应自带的 [User.id]，它就是当前
     * 在线用户的归属依据：入库前以解析器的归属为准做守卫——归属与本响应
     * 不一致（登出间隙已作废、换号窗口已归属新账号）时整批跳过；归属未解析
     * 且未被登出作废时，才把响应 id 回填解析器（写穿回填，与登录/启动恢复的
     * 权威回填分开）。avatarFileId 未变时沿用已缓存的预签名地址（它只能在线
     * 换取，离线重放时仍指向 Coil 磁盘缓存里的同一张图）；换了头像则不沿用。
     */
    suspend fun putUser(user: User)

    /**
     * 头像预签名地址写穿。仅当缓存行的 avatar_file_id 与 [fileId] 一致时写入，
     * 防止别的文件地址串进资料行。
     */
    suspend fun putAvatarUrl(fileId: String, url: String)

    /** 离线读取当前用户的资料；没有缓存（归属也解析不到）时返回 null */
    suspend fun read(): CachedAccountProfile?

    /** 登出 / 注销 / 设备被下线：整表清空（与对话缓存同一时机） */
    suspend fun clear()
}

/** 兜底空实现：不缓存不读取。用于手工构造（既有单测默认参数）等无缓存场景 */
object NoopAccountProfileCacheStore : AccountProfileCacheStore {
    override suspend fun putUser(user: User) = Unit
    override suspend fun putAvatarUrl(fileId: String, url: String) = Unit
    override suspend fun read(): CachedAccountProfile? = null
    override suspend fun clear() = Unit
}
