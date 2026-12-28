package com.todoapp.data.repository

import android.content.Context
import com.todoapp.config.AppConfig
import com.todoapp.data.local.Category
import com.todoapp.data.local.CategoryDao
import com.todoapp.data.local.DeltaChange
import com.todoapp.data.local.DeltaQueueDao
import com.todoapp.data.local.SyncMeta
import com.todoapp.data.local.SyncMetaDao
import com.todoapp.data.local.Task
import com.todoapp.data.local.TaskDao
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.remote.TaskResponse
import com.todoapp.utils.DateTimeUtils
import com.todoapp.utils.JwtUtils
import com.todoapp.utils.Result
import com.google.gson.Gson
import kotlinx.coroutines.flow.Flow
import java.util.UUID

class TaskRepository(
    private val taskDao: TaskDao,
    private val deltaQueueDao: DeltaQueueDao,
    private val syncMetaDao: SyncMetaDao,
    private val categoryDao: CategoryDao,
    private val context: Context
) {

    /** 任务流：按当前登录用户过滤，避免多账号在同设备上互相可见 */
    fun getAllTasks(): Flow<List<Task>> = taskDao.getAllTasks(getCurrentUserId())

    private fun getCurrentUserId(): String {
        // 游客态优先：进入游客模式前若残留登录令牌（如从"重新配对"入口进游客），
        // 任务必须归属游客标识，否则登录后 migrateGuestTasks 永远找不到这批数据
        if (AppConfig.isGuestMode(context)) {
            return AppConfig.GUEST_USER_ID
        }
        return try {
            val token = RetrofitClient.getAccessToken(context)
            if (token.isNotEmpty()) {
                JwtUtils.parseUserId(token)
            } else {
                AppConfig.GUEST_USER_ID
            }
        } catch (e: Exception) {
            AppConfig.GUEST_USER_ID
        }
    }

    suspend fun getTaskById(id: Long): Result<Task> {
        return Result.runCatching {
            taskDao.getTaskById(id) ?: throw NoSuchElementException("Task not found with id: $id")
        }
    }

    suspend fun getTaskByLocalId(localId: String): Result<Task> {
        return Result.runCatching {
            taskDao.getTaskByLocalId(localId) ?: throw NoSuchElementException("Task not found with localId: $localId")
        }
    }

    /** 按截止日期区间查询任务（日历视图使用），限定当前用户防止多账号串号 */
    suspend fun getTasksDueBetween(startIso: String, endIso: String): Result<List<Task>> {
        return Result.runCatching {
            taskDao.getTasksDueBetween(getCurrentUserId(), startIso, endIso)
        }
    }

    suspend fun insertTask(task: Task): Result<Long> {
        return Result.runCatching {
            taskDao.insertTask(task)
        }
    }

    suspend fun updateTask(task: Task): Result<Unit> {
        return Result.runCatching {
            val updatedTask = task.copy(
                updatedAt = DateTimeUtils.getCurrentTimestamp(),
                lastModified = DateTimeUtils.getCurrentTimestamp()
            )
            taskDao.updateTask(updatedTask)

            // 编辑同样进入同步队列，避免服务器变更下发时用旧值覆盖本地编辑
            addToDeltaQueue("update", updatedTask)
        }
    }

    /**
     * 手动排序：更新任务 sort_order 并入 delta 队列。
     * payload 为 Task 全量快照（camelCase），由 SyncPayloadConverter 翻译为服务端 snake_case 字段。
     */
    suspend fun persistSortOrder(task: Task, newSortOrder: Double): Result<Unit> {
        return Result.runCatching {
            val updatedTask = task.copy(
                sortOrder = newSortOrder,
                updatedAt = DateTimeUtils.getCurrentTimestamp(),
                lastModified = DateTimeUtils.getCurrentTimestamp()
            )
            taskDao.updateTask(updatedTask)
            addToDeltaQueue("update", updatedTask)
        }
    }

    suspend fun deleteTask(task: Task): Result<Unit> {
        return Result.runCatching {
            val deletedTask = task.copy(
                isDeleted = true,
                updatedAt = DateTimeUtils.getCurrentTimestamp(),
                lastModified = DateTimeUtils.getCurrentTimestamp()
            )
            taskDao.updateTask(deletedTask)

            addToDeltaQueue("delete", task)
        }
    }

    suspend fun toggleTaskCompletion(task: Task): Result<Unit> {
        return Result.runCatching {
            val now = DateTimeUtils.getCurrentTimestamp()
            val updatedTask = if (task.status != "done") {
                // 完成：记住勾选前状态，取消完成时恢复，避免 in_progress/archived 被抹掉
                task.copy(
                    status = "done",
                    previousStatus = task.status,
                    updatedAt = now,
                    lastModified = now,
                    completedAt = now
                )
            } else {
                task.copy(
                    status = task.previousStatus ?: "todo",
                    previousStatus = null,
                    updatedAt = now,
                    lastModified = now,
                    completedAt = null
                )
            }
            taskDao.updateTask(updatedTask)

            addToDeltaQueue("update", updatedTask)
        }
    }

    /**
     * 保留本地版本：把本地任务当前字段作为一次 update delta 重新入队，等待下一轮同步上传。
     * @param clientVersion 冲突裁决时的服务端版本（"保留本地"重放用作 CV，避免与 oldVer 失配反复冲突）；
     *                      传 0 时回退为本地 task.serverVersion
     */
    suspend fun requeueLocalEdit(localId: String, clientVersion: Int): Result<Unit> {
        return Result.runCatching {
            val task = taskDao.getTaskByLocalId(localId)
                ?: throw NoSuchElementException("本地任务不存在: $localId")
            val effectiveCv = if (clientVersion > 0) clientVersion else task.serverVersion
            enqueueUpdateDelta(task, effectiveCv)
        }
    }

    /**
     * 使用服务器版本：以服务端最新内容全量覆盖本地字段（可空字段 null = 清除），
     * 并清掉该任务滞留的 update/delete delta，避免陈旧本地增量再次上传把服务器版本冲掉。
     */
    suspend fun applyServerTask(localId: String, server: TaskResponse): Result<Unit> {
        return Result.runCatching {
            val task = taskDao.getTaskByLocalId(localId)
                ?: throw NoSuchElementException("本地任务不存在: $localId")
            val now = DateTimeUtils.getCurrentTimestamp()
            val updated = task.copy(
                title = server.title,
                description = server.description ?: "",
                status = server.status,
                priority = server.priority ?: "medium",
                dueAt = server.dueAt,
                completedAt = server.completedAt,
                // 版本号回写：以服务端当前版本为后续编辑的基线 CV（旧服务端不下发时保留本地值）
                serverVersion = server.serverVersion ?: task.serverVersion,
                sortOrder = server.sortOrder ?: 0.0,
                recurrenceType = server.recurrenceType ?: "",
                recurrenceSeriesId = server.recurrenceSeriesId ?: "",
                // 分类：服务端 0 = 已归"未分类"（删除分类批量修正）；null = 旧服务端未下发（保留本地）
                categoryId = server.categoryId ?: task.categoryId,
                updatedAt = server.updatedAt ?: now,
                lastModified = server.updatedAt ?: now
            )
            taskDao.updateTask(updated)
            // 仅清 update/delete 滞留 delta，insert 必须保留（任务可能尚未被服务端确认）
            deltaQueueDao.deleteMutationsByLocalId(localId)
        }
    }

    /** 冲突任务被服务端删除（404/410）时：本地软删并清滞留 delta，与其他设备删除语义一致 */
    suspend fun softDeleteTaskForConflict(localId: String): Result<Unit> {
        return Result.runCatching {
            val task = taskDao.getTaskByLocalId(localId)
                ?: return@runCatching Unit
            val now = DateTimeUtils.getCurrentTimestamp()
            taskDao.updateTask(task.copy(isDeleted = true, updatedAt = now, lastModified = now))
            deltaQueueDao.deleteMutationsByLocalId(localId)
        }
    }

    suspend fun createTask(
        title: String,
        description: String = "",
        status: String = "todo",
        priority: String = "medium",
        dueAt: String? = null,
        categoryId: Long = 0
    ): Result<Task> {
        return Result.runCatching {
            val timestamp = DateTimeUtils.getCurrentTimestamp()
            val localId = UUID.randomUUID().toString()
            val userId = getCurrentUserId()

            val task = Task(
                localId = localId,
                userId = userId,
                title = title,
                description = description,
                status = status,
                priority = priority,
                dueAt = dueAt,
                categoryId = categoryId,
                createdAt = timestamp,
                updatedAt = timestamp,
                lastModified = timestamp
            )

            val taskId = taskDao.insertTask(task)

            val delta = DeltaChange(
                localId = localId,
                op = "insert",
                payload = Gson().toJson(task),
                clientVersion = 1,
                timestamp = timestamp
            )
            deltaQueueDao.insertDelta(delta)

            task.copy(id = taskId)
        }
    }

    suspend fun getPendingDeltas(): Result<List<DeltaChange>> {
        return Result.runCatching {
            deltaQueueDao.getAllDeltas()
        }
    }

    suspend fun clearDelta(id: Long): Result<Unit> {
        return Result.runCatching {
            deltaQueueDao.deleteDelta(id)
        }
    }

    /** 登出时清空待同步队列：避免前一账号的离线修改以新账号身份上传，造成跨账号数据串写 */
    suspend fun clearDeltaQueue(): Result<Unit> {
        return Result.runCatching {
            deltaQueueDao.deleteAllDeltas()
        }
    }

    /**
     * 游客任务并入登录账号：仅迁移任务归属，待同步队列原样保留，
     * 后续同步会以新账号身份自动上传，实现"离线记账、登录后合并"。
     * @return 迁移的任务条数
     */
    suspend fun migrateGuestTasks(newUserId: String): Result<Int> {
        return Result.runCatching {
            taskDao.migrateTasksUserId(AppConfig.GUEST_USER_ID, newUserId)
        }
    }

    /**
     * 游客分类预置：游客模式离线可用默认三分类给任务打标（管理入口隐藏）。
     * 幂等：该账号已有分类缓存时不重复写入。
     */
    suspend fun ensureGuestCategories() {
        if (categoryDao.countByUser(AppConfig.GUEST_USER_ID) > 0) return
        val now = DateTimeUtils.getCurrentTimestamp()
        categoryDao.insertAll(
            listOf(
                Category(1L, AppConfig.GUEST_USER_ID, "工作", "#3b82f6", 0.0, now, now),
                Category(2L, AppConfig.GUEST_USER_ID, "生活", "#10b981", 1.0, now, now),
                Category(3L, AppConfig.GUEST_USER_ID, "其他", "#f59e0b", 2.0, now, now)
            )
        )
    }

    /** 按账号读分类缓存（游客态读预置三分类，登录态读服务端回写的全量缓存） */
    suspend fun getCategories(userId: String): List<Category> {
        return categoryDao.getCategories(userId)
    }

    /**
     * 登录后把游客任务的分类按名称映射到服务端分类（migrateGuestTasks 之后调用）：
     * 命中服务端同名分类用其 ID；未命中归 0（未分类）。服务端分类缓存须已刷新。
     */
    suspend fun mapGuestTaskCategories(newUserId: String) {
        val guestCats = categoryDao.getCategories(AppConfig.GUEST_USER_ID)
        if (guestCats.isEmpty()) return
        val serverByName = categoryDao.getCategories(newUserId).associateBy { it.name }
        for (guest in guestCats) {
            taskDao.mapCategoryId(newUserId, guest.id, serverByName[guest.name]?.id ?: 0L)
        }
    }

    /** 分类管理操作（增/改/删）成功后即时更新本地缓存，不等下一轮同步全量刷新 */
    suspend fun refreshLocalCategories(userId: String, list: List<Category>) {
        categoryDao.deleteAllByUser(userId)
        if (list.isNotEmpty()) categoryDao.insertAll(list)
    }

    /**
     * 登录钩子（migrateGuestTasks 之后调用）：刷新登录账号的服务端分类缓存，
     * 并把游客任务的分类按名称映射到服务端分类（未命中归"未分类"）。
     * 接口失败返回 Error，调用方 fail-soft 不阻断登录
     */
    suspend fun onLoginCategories(userId: String): Result<Unit> {
        return Result.runCatching {
            val response = RetrofitClient.getApiService(context).getCategories()
            check(response.isSuccessful) { "分类列表拉取失败: HTTP ${response.code()}" }
            val now = DateTimeUtils.getCurrentTimestamp()
            val list = (response.body() ?: emptyList()).map {
                Category(it.id, userId, it.name, it.color ?: "", it.sortOrder ?: 0.0, now, now)
            }
            refreshLocalCategories(userId, list)
            mapGuestTaskCategories(userId)
        }
    }

    /** 当前身份可见的分类缓存：游客态确保预置三分类可用（离线可打标），登录态读服务端回写缓存 */
    suspend fun getCategoriesForCurrent(): List<Category> {
        val userId = getCurrentUserId()
        if (userId == AppConfig.GUEST_USER_ID) {
            ensureGuestCategories()
        }
        return getCategories(userId)
    }

    /** 当前用户 ID（管理操作归属；游客态返回 GUEST_USER_ID） */
    fun currentUserId(): String = getCurrentUserId()

    /** 删除分类后本地任务即时归"未分类"（与服务端归零一致，不等下轮同步） */
    suspend fun zeroTaskCategoryId(userId: String, categoryId: Long) {
        if (categoryId <= 0) return
        taskDao.zeroCategoryTasks(userId, categoryId)
    }

    suspend fun getSyncMeta(userId: String): Result<SyncMeta?> {
        return Result.runCatching {
            syncMetaDao.getSyncMeta(userId)
        }
    }

    suspend fun updateSyncMeta(userId: String, lastCursor: Long): Result<Unit> {
        return Result.runCatching {
            // 保留已有的 lastServerVersion，避免仅更新游标时把版本号重置为 0
            val previous = syncMetaDao.getSyncMeta(userId)
            syncMetaDao.insertSyncMeta(
                SyncMeta(
                    userId = userId,
                    lastCursor = lastCursor,
                    lastServerVersion = previous?.lastServerVersion ?: 0
                )
            )
        }
    }

    private suspend fun addToDeltaQueue(operation: String, task: Task) {
        val delta = DeltaChange(
            localId = task.localId,
            op = operation,
            payload = Gson().toJson(task),
            // 乐观锁契约：服务端 update/delete 以 CV == 读取时刻 oldVer 判定正常路径，
            // CV != oldVer 走智能合并（产生冲突记录）。本地 task.serverVersion 是"上次同步
            // 回写的服务端版本"，即本次编辑的基线版本，直接作为 CV。旧实现误用
            // serverVersion + 1，使每次编辑 CV 都落后/超前于 oldVer，反复触发虚假冲突。
            clientVersion = task.serverVersion,
            timestamp = DateTimeUtils.getCurrentTimestamp()
        )
        if (operation == "insert") {
            deltaQueueDao.insertDelta(delta)
            return
        }
        // 合并同一任务的重复修改：payload 为任务全量快照，新 delta 完全覆盖旧 mutation，
        // 避免陈旧 delta 反复重发触发服务端冲突合并
        if (task.serverId != null) {
            // 已同步任务：直接替换其全部待同步 delta
            deltaQueueDao.deleteDeltasByLocalId(task.localId)
        } else {
            // 未同步任务：insert 必须保留（服务端尚未见过该任务），仅合并旧的 update/delete
            deltaQueueDao.deleteMutationsByLocalId(task.localId)
        }
        deltaQueueDao.insertDelta(delta)
    }

    /** 冲突"保留本地"重放：以指定 clientVersion 入队一次 update delta（CV 取自冲突记录的服务端版本） */
    private suspend fun enqueueUpdateDelta(task: Task, clientVersion: Int) {
        val delta = DeltaChange(
            localId = task.localId,
            op = "update",
            payload = Gson().toJson(task),
            clientVersion = clientVersion,
            timestamp = DateTimeUtils.getCurrentTimestamp()
        )
        if (task.serverId != null) {
            deltaQueueDao.deleteDeltasByLocalId(task.localId)
        } else {
            deltaQueueDao.deleteMutationsByLocalId(task.localId)
        }
        deltaQueueDao.insertDelta(delta)
    }
}
