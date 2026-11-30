package com.poachedegg.agentmate.ui.layout

/**
 * 列表 + 详情双栏的选中状态机（纯逻辑，无 Compose / Android 依赖，JVM 单测固化）：
 * - 从列表路由进入：无初始选中（`fromRoute(null)`），右栏显示引导占位；
 * - 从详情路由直进（深链 / 通知 / 统计页入口等）：路由参数即初始选中，
 *   左栏自动选中对应条目（`fromRoute(routeItemId)`）；
 * - 点选左栏条目即切换右栏详情，**不做导航**——左栏滚动位置因此得以保留；
 * - 右栏删除当前条目后清空选中，回到引导占位（删除动作在详情路由整页形态
 *   下是弹栈，双栏形态下改为清选中，由挂载处按回调区分）。
 *
 * 不可变值对象：组合层用 rememberSaveable 存取（Saver 在挂载处定义，本文件
 * 不引 Compose 依赖），重复选中同一项返回自身，避免触发无谓的右栏重组。
 */
data class ListDetailSelection(val selectedId: String? = null) {

    /** 右栏当前是否有详情可看（无则渲染引导占位） */
    val hasSelection: Boolean get() = selectedId != null

    /** 某一左栏条目当前是否处于选中态（高亮用） */
    fun isSelected(id: String): Boolean = selectedId == id

    /** 点选左栏条目：换成新详情；点当前已选中项返回自身（幂等，不触发重组） */
    fun select(id: String): ListDetailSelection =
        if (id == selectedId) this else copy(selectedId = id)

    /** 右栏删除当前条目 / 右栏「返回」：清空选中回到占位 */
    fun clear(): ListDetailSelection = copy(selectedId = null)

    companion object {
        /**
         * 双栏初始选中：路由参数即选中项（详情路由 / 深链直进详情时左栏
         * 选中对应条目），列表路由传 null（不选中，右栏占位）。
         */
        fun fromRoute(routeItemId: String?): ListDetailSelection =
            ListDetailSelection(selectedId = routeItemId)
    }
}
