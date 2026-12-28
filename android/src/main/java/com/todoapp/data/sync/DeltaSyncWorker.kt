package com.todoapp.data.sync

import android.content.Context
import androidx.room.withTransaction
import androidx.work.*
import com.todoapp.data.local.AppDatabase
import com.todoapp.data.local.Category
import com.todoapp.data.local.DeltaChange
import com.todoapp.data.local.SyncMeta
import com.todoapp.data.local.Task
import com.todoapp.data.remote.DeltaChangeRequest
import com.todoapp.data.remote.FieldConflict
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.remote.SyncRequest
import com.todoapp.data.remote.SyncResponse
import com.todoapp.config.AppConfig
import com.todoapp.config.SyncConfig
import com.todoapp.utils.DateTimeUtils
import com.todoapp.utils.JwtUtils
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.withContext
import java.util.UUID
import java.util.concurrent.TimeUnit

class DeltaSyncWorker(
    context: Context,
    params: WorkerParameters
) : CoroutineWorker(context, params) {

    private val database = AppDatabase.getInstance(context)
    private val apiService = RetrofitClient.getApiService(context)

    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        // 进程内互斥：手动同步与周期同步并发时，后到者直接跳过，避免重复消费同一批 delta
        if (!syncMutex.tryLock()) {
            return@withContext Result.success()
        }
        try {
            doSync()
        } finally {
            syncMutex.unlock()
        }
    }

    private suspend fun doSync(): Result = withContext(Dispatchers.IO) {
        try {
            // 游客模式无登录态：直接跳过同步，任务保留在本地待登录后合并上传
            if (AppConfig.isGuestMode(applicationContext)) {
                return@withContext Result.success()
            }

            // 仅拦截未登录/凭据异常；过期 token 放行，
            // 由网络层的 401→自动续期→重试链路统一处理（预检拦截会导致过期后同步永久失效）
            val token = RetrofitClient.getAccessToken(applicationContext)
            val validationResult = JwtUtils.validateAccessToken(token)

            when (validationResult) {
                is JwtUtils.TokenValidation.Expired -> {
                    // 放行：网络层会先刷新 token 再重试
                }
                is JwtUtils.TokenValidation.InvalidFormat,
                is JwtUtils.TokenValidation.InvalidType,
                is JwtUtils.TokenValidation.Error -> {
                    android.util.Log.e("DeltaSyncWorker", "Token validation failed: $validationResult")
                    return@withContext Result.failure()
                }
                is JwtUtils.TokenValidation.Valid -> {
                    // Token有效，继续同步
                }
            }

            // 空队列不跳过：也需带游标拉取其他设备产生的服务端变更，
            // 否则 Android 变成纯被动设备（只看不改时永远收不到新任务）
            val pendingDeltas = database.deltaQueueDao().getAllDeltas()

            // Get current user ID from secure storage
            val userId = getCurrentUserId()
            val syncMeta = database.syncMetaDao().getSyncMeta(userId)
            // 变更序列游标：0 = 尚无基线（服务端拉全量历史）
            val lastCursor = syncMeta?.lastCursor ?: 0L

            // 分类缓存刷新（在线管理 + 本地缓存）：失败 fail-soft，沿用旧缓存不阻断任务同步
            refreshCategories(userId)

            // 组装上传批次：
            // 1) insert 尚未被服务端确认（本地 serverId 为空）的任务，其 update/delete 本轮延迟发送，
            //    待 insert ack 回填 serverId 后下一轮再传，避免服务端因 payload 缺少任务 ID 而跳过，
            //    导致“离线创建后再编辑”的内容被静默丢弃；
            // 2) update/delete 以上传时刻本地的 serverId 为准注入 payload（冻结 payload 可能缺失或过期）；
            // 3) 本地任务已不存在的滞留 delta 直接清理，防止无限重发。
            val changes = mutableListOf<DeltaChangeRequest>()
            val staleDeltas = mutableListOf<DeltaChange>()
            val insertSent = mutableSetOf<String>()
            val taskCache = mutableMapOf<String, Task?>()

            for (delta in pendingDeltas) {
                when (delta.op) {
                    "insert" -> {
                        // 同一任务仅发送一条 insert（正常至多一条，防御重复滞留）
                        if (insertSent.add(delta.localId)) {
                            changes += DeltaChangeRequest(
                                localId = delta.localId,
                                op = delta.op,
                                payload = SyncPayloadConverter.payloadForServer(delta.payload),
                                clientVersion = delta.clientVersion
                            )
                        } else {
                            staleDeltas += delta
                        }
                    }
                    "update", "delete" -> {
                        val task = taskCache.getOrPut(delta.localId) {
                            database.taskDao().getTaskByLocalId(delta.localId)
                        }
                        val serverId = task?.serverId
                        when {
                            task == null -> staleDeltas += delta
                            serverId == null -> {
                                // insert 未确认：延迟到下一轮，保留 delta 待后续上传
                            }
                            else -> {
                                val payload = SyncPayloadConverter.payloadForServer(delta.payload).toMutableMap()
                                payload["id"] = serverId
                                changes += DeltaChangeRequest(
                                    localId = delta.localId,
                                    op = delta.op,
                                    payload = payload,
                                    clientVersion = delta.clientVersion
                                )
                            }
                        }
                    }
                    else -> staleDeltas += delta
                }
            }

            if (changes.isEmpty()) {
                // 没有可上传的变更（全部为滞留项或空队列）：先清理滞留 delta 再带游标拉取服务端变更。
                // 滞留项按定义不可上传（本地任务已删 / insert 重发 / 未知 op），清理后重试幂等，
                // 不会丢数据；清理放在网络请求之前，避免每轮同步都重复重放无效 delta
                if (staleDeltas.isNotEmpty()) {
                    database.withTransaction {
                        staleDeltas.forEach { database.deltaQueueDao().deleteDelta(it.id) }
                    }
                }
            }

            // 与服务端单批上限对齐：积压超过 500 条时只上传前 500 条，
            // 其余滞留队列下轮继续（delta 在收到回执前不会被删除）
            val uploadBatch = if (changes.size > MAX_SYNC_BATCH) {
                android.util.Log.i("DeltaSyncWorker", "积压 ${changes.size} 条超上限，本轮仅上传前 $MAX_SYNC_BATCH 条")
                changes.take(MAX_SYNC_BATCH)
            } else {
                changes
            }

            val request = SyncRequest(lastCursor, uploadBatch)
            val response = apiService.sync(request)

            val syncBody = response.body()
            if (!response.isSuccessful || syncBody == null) {
                // 401：续期已失败（refresh token 失效），需重新登录，重试无意义
                if (response.code() == 401) {
                    return@withContext Result.failure()
                }
                return@withContext Result.retry()
            }
            val syncResponse = syncBody

            // 以下变更落库整体包裹在单个事务中：客户端回执清理 + 服务端变更应用 + 冲突记录 +
            // 同步元数据写入必须原子生效；中途异常整体回滚，下一轮重试可干净重放
            database.withTransaction {
                // 滞留 delta（重复 insert / 本地任务已不存在 / 未知操作）在同步成功后才清理，
                // 与回执处理同一事务：请求失败时保持原样，下一轮可重新判定
                staleDeltas.forEach { database.deltaQueueDao().deleteDelta(it.id) }

                for (clientChange in syncResponse.clientChanges) {
                    val localTask = database.taskDao().getTaskByLocalId(clientChange.localId)
                    when (clientChange.op) {
                        "insert" -> {
                            if (localTask != null && localTask.serverId == null && clientChange.serverId > 0) {
                                database.taskDao().updateTask(
                                    localTask.copy(
                                        serverId = clientChange.serverId,
                                        // CV 对齐关键：insert 回执带服务端确认版本（正常=1，
                                        // 幂等重发=既有任务版本），必须回写本地 serverVersion。
                                        // 否则后续 update/delete 的 CV（= 本地 serverVersion）落后
                                        // 服务端 oldVer，乐观锁失配反复产生虚假冲突
                                        serverVersion = clientChange.serverVersion ?: 1
                                    )
                                )
                            }
                            database.deltaQueueDao().deleteDeltasByLocalIdAndOp(clientChange.localId, "insert")
                        }
                        "delete" -> {
                            // 无论服务端是“已删除”还是“任务本就不存在”，删除目的均已达成
                            database.deltaQueueDao().deleteDeltasByLocalIdAndOp(clientChange.localId, "delete")
                        }
                        "update" -> {
                            if (clientChange.serverId > 0 && clientChange.reason != "version_conflict") {
                                // 正常回执或校验拒绝（validation_error）：服务端已给出裁决，清除待发 delta。
                                // version_conflict 除外：服务端因并发修改拒绝了本次编辑，
                                // 保留 delta 下一轮重发（届时按 CV 失配走智能合并，编辑不丢）
                                database.deltaQueueDao().deleteDeltasByLocalIdAndOp(clientChange.localId, "update")
                            } else if ((clientChange.reason == "not_found" || clientChange.reason == "already_deleted") && localTask != null && localTask.serverId != null) {
                                // 服务端返回 reason=not_found：任务已硬删；already_deleted：任务已被他端软删。
                                // 本地同步软删并清理 delta（删除态亦随服务端变更拉取送达，二者幂等）
                                database.taskDao().softDeleteTask(localTask.id, DateTimeUtils.getCurrentTimestamp())
                                database.deltaQueueDao().deleteDeltasByLocalIdAndOp(clientChange.localId, "update")
                            }
                            // missing_id / validation_error（本地任务尚未同步却收到 update 回执）：
                            // 保留 delta，下一轮按延迟策略重发，避免丢编辑。属防御性兜底。
                        }
                    }
                }

                applyServerSide(syncResponse, userId, syncMeta?.lastServerVersion ?: 0)
            }

            // has_more 续拉页：服务端单页上限 1000，大批量变更须以游标继续拉取，
            // 否则其余变更要等下个周期任务（≥15 分钟）才可见。每页独立事务落库；
            // 续拉失败不整轮重试——已落库页的水位已写入，下轮从新水位继续即可
            var cursor = syncResponse.lastCursor
            var hasMore = syncResponse.hasMore
            // 续拉页的 lastServerVersion 回退基线须随已应用页滚动，否则"恰好整页拉满、
            // 续拉页为空"时回写的仍是首次同步前的旧基线，把首页推进的水位倒退
            var fallbackVer = maxOf(
                syncMeta?.lastServerVersion ?: 0,
                syncResponse.serverChanges.maxOfOrNull { it.serverVersion } ?: 0
            )
            while (hasMore) {
                val nextResp = apiService.sync(SyncRequest(cursor, emptyList()))
                val page = nextResp.body()
                if (!nextResp.isSuccessful || page == null) {
                    android.util.Log.w("DeltaSyncWorker", "同步续拉页失败 (${nextResp.code()})，下轮从已写水位继续")
                    break
                }
                database.withTransaction {
                    applyServerSide(page, userId, fallbackVer)
                }
                fallbackVer = maxOf(fallbackVer, page.serverChanges.maxOfOrNull { it.serverVersion } ?: 0)
                if (page.lastCursor <= cursor) break // 游标停滞守卫：服务端不前进游标即停止，避免死循环
                cursor = page.lastCursor
                hasMore = page.hasMore
            }

            Result.success()
        } catch (e: CancellationException) {
            // 取消是 WorkManager 的正常协作信号（如用户登出/任务被替换），
            // 不能被当成同步失败重试，否则会与新的同步任务互相顶替
            throw e
        } catch (e: com.todoapp.data.crypto.CryptoInterceptor.LocalCryptoException) {
            // 本地加密故障（设备密钥损坏/不可用）：服务端退避重试无意义，
            // 本地密钥状态不会自行恢复，标记终端失败并提示重新配对
            android.util.Log.e("DeltaSyncWorker", "本地加密故障，需重新配对设备: ${e.message}")
            Result.failure()
        } catch (e: Exception) {
            if (runAttemptCount < 3) {
                Result.retry()
            } else {
                Result.failure()
            }
        }
    }

    private fun getCurrentUserId(): String {
        return try {
            // Extract user ID from access token (JWT payload)
            val token = RetrofitClient.getAccessToken(applicationContext)
            if (token.isNotEmpty()) {
                JwtUtils.parseUserId(token)
            } else {
                AppConfig.GUEST_USER_ID
            }
        } catch (e: Exception) {
            AppConfig.GUEST_USER_ID
        }
    }

    /**
     * 应用同步响应的服务端侧内容：任务变更 + 冲突记录 + 水位。
     * 调用方须已在 database.withTransaction 内：首页与 delta 回执清理同事务（原子），
     * has_more 续拉页各自独立事务落库。
     */
    private suspend fun applyServerSide(page: SyncResponse, userId: String, fallbackServerVersion: Int) {
        // 再应用服务端变更：按 serverId 匹配本地任务；不存在且未删除 → 其他设备新建的任务，插入本地
        for (serverChange in page.serverChanges) {
            val existing = database.taskDao().getTaskByServerId(userId, serverChange.id)
            if (existing != null) {
                if (serverChange.isDeleted) {
                    database.taskDao().softDeleteTask(existing.id, serverChange.updatedAt)
                    continue
                }
                // 本地仍有待上传的修改时保留本地值：服务端 insert 回显/冲突合并结果
                // 携带的可能是创建时旧值，直接覆盖会冲掉尚未同步的离线编辑
                val pendingMutations = database.deltaQueueDao().countPendingMutations(existing.localId)
                if (pendingMutations > 0) {
                    continue
                }
                database.taskDao().updateTask(
                    existing.copy(
                        serverId = serverChange.id,
                        serverVersion = serverChange.serverVersion,
                        title = serverChange.title ?: existing.title,
                        description = serverChange.description ?: existing.description,
                        status = serverChange.status ?: existing.status,
                        priority = serverChange.priority ?: existing.priority,
                        dueAt = serverChange.dueAt ?: existing.dueAt,
                        // completed_at 以服务端为唯一事实源：null/空串 = 已清除，一律覆盖本地
                        completedAt = serverChange.completedAt?.takeIf { it.isNotBlank() },
                        updatedAt = serverChange.updatedAt,
                        isDeleted = false,
                        sortOrder = serverChange.sortOrder ?: existing.sortOrder,
                        recurrenceType = serverChange.recurrenceType ?: existing.recurrenceType,
                        recurrenceSeriesId = serverChange.recurrenceSeriesId ?: existing.recurrenceSeriesId,
                        // 分类：0 = 服务端已归零（删除分类批量修正），null = 旧服务端未下发（保留本地）
                        categoryId = serverChange.categoryId ?: existing.categoryId
                    )
                )
            } else if (!serverChange.isDeleted) {
                val timestamp = serverChange.updatedAt
                // 优先按 local_id 精确匹配本地尚未同步的离线任务（离线创建后回执丢失时的自愈），
                // 不按标题猜测，避免同名不同任务被错误合并
                val ghost = serverChange.localId
                    ?.takeIf { it.isNotEmpty() }
                    ?.let { database.taskDao().getUnsyncedTaskByLocalId(it) }
                if (ghost != null) {
                    database.taskDao().updateTask(
                        ghost.copy(
                            serverId = serverChange.id,
                            serverVersion = serverChange.serverVersion,
                            description = serverChange.description ?: ghost.description,
                            status = serverChange.status ?: ghost.status,
                            priority = serverChange.priority ?: ghost.priority,
                            dueAt = serverChange.dueAt ?: ghost.dueAt,
                            completedAt = serverChange.completedAt?.takeIf { it.isNotBlank() },
                            updatedAt = serverChange.updatedAt,
                            lastModified = serverChange.updatedAt,
                            sortOrder = serverChange.sortOrder ?: ghost.sortOrder,
                            recurrenceType = serverChange.recurrenceType ?: ghost.recurrenceType,
                            recurrenceSeriesId = serverChange.recurrenceSeriesId ?: ghost.recurrenceSeriesId,
                            categoryId = serverChange.categoryId ?: ghost.categoryId
                        )
                    )
                } else {
                    database.taskDao().insertTask(
                        Task(
                            localId = UUID.randomUUID().toString(),
                            serverId = serverChange.id,
                            userId = userId,
                            serverVersion = serverChange.serverVersion,
                            title = serverChange.title ?: "",
                            description = serverChange.description ?: "",
                            status = serverChange.status ?: "todo",
                            priority = serverChange.priority ?: "medium",
                            dueAt = serverChange.dueAt,
                            completedAt = serverChange.completedAt?.takeIf { it.isNotBlank() },
                            createdAt = timestamp,
                            updatedAt = timestamp,
                            lastModified = timestamp,
                            sortOrder = serverChange.sortOrder ?: 0.0,
                            recurrenceType = serverChange.recurrenceType ?: "",
                            recurrenceSeriesId = serverChange.recurrenceSeriesId ?: "",
                            categoryId = serverChange.categoryId ?: 0L
                        )
                    )
                }
            }
        }

        for (conflict in page.conflicts) {
            // 按 (localId, serverId) 去重：version_conflict 的 delta 滞留逐轮重放，
            // 不去重时同一冲突每轮同步都新增一行，conflicts 表无界增长
            val existing = database.conflictDao().getConflictByKey(conflict.localId, conflict.serverId)
            val record = com.todoapp.data.local.Conflict(
                localId = conflict.localId,
                serverId = conflict.serverId,
                reason = conflict.reason,
                options = conflict.options?.joinToString(",") ?: "",
                serverVersion = conflict.serverVersion ?: 0,
                // 字段级冲突明细 JSON（裁决页展示逐字段差异）；旧服务端不下发时落空串
                fieldConflicts = serializeFieldConflicts(conflict.conflicts),
                createdAt = java.time.Instant.now().toString()
            )
            if (existing != null) {
                database.conflictDao().deleteConflict(existing.id)
            }
            database.conflictDao().insertConflict(record)
        }

        // 记录服务端变更序列水位与最新版本号，供下一轮增量拉取使用
        val maxServerVersion = page.serverChanges
            .maxOfOrNull { it.serverVersion }
            ?: fallbackServerVersion
        database.syncMetaDao().insertSyncMeta(
            SyncMeta(
                userId = userId,
                lastCursor = page.lastCursor,
                lastServerVersion = maxServerVersion
            )
        )
    }

    // 字段级冲突明细序列化为 JSON 存储；服务端未下发明细（null/空）返回空串
    private fun serializeFieldConflicts(fields: List<FieldConflict>?): String {
        if (fields.isNullOrEmpty()) return ""
        return com.google.gson.Gson().toJson(fields)
    }

    /**
     * 分类缓存全量刷新（在线管理 + 本地缓存策略）：
     * 成功时原子替换该用户的 categories 缓存（删除全量 + 写入全量同事务，避免中间空窗）；
     * 任何失败（网络/解析/存储）仅记日志并沿用旧缓存——分类是低频配置，不阻断任务同步主体
     */
    private suspend fun refreshCategories(userId: String) {
        if (userId.isEmpty() || userId == AppConfig.GUEST_USER_ID) return
        try {
            val response = apiService.getCategories()
            if (!response.isSuccessful || response.body() == null) return
            val now = DateTimeUtils.getCurrentTimestamp()
            val list = response.body()!!.map {
                Category(
                    id = it.id,
                    userId = userId,
                    name = it.name,
                    color = it.color ?: "",
                    sortOrder = it.sortOrder ?: 0.0,
                    createdAt = now,
                    updatedAt = now
                )
            }
            database.withTransaction {
                val dao = database.categoryDao()
                dao.deleteAllByUser(userId)
                if (list.isNotEmpty()) dao.insertAll(list)
            }
        } catch (e: Exception) {
            android.util.Log.w("DeltaSyncWorker", "分类缓存刷新失败，沿用本地缓存: ${e.message}")
        }
    }

    companion object {
        const val WORK_NAME = "DeltaSyncWorker"

        /** 单轮同步上传上限：与服务端批量校验（500 条）对齐，防积压超限被整批拒绝 */
        const val MAX_SYNC_BATCH = 500

        /** 手动同步专用唯一名：与周期任务分开入队，避免互相顶替 */
        const val MANUAL_WORK_NAME = "DeltaSyncWorker.manual"

        /** 同一时刻仅允许一个同步任务处理 delta 队列 */
        private val syncMutex = Mutex()

        fun schedule(context: Context) {
            val constraints = Constraints.Builder()
                .setRequiredNetworkType(NetworkType.CONNECTED)
                .build()

            // WorkManager 周期任务下限为 15 分钟
            val request = PeriodicWorkRequestBuilder<DeltaSyncWorker>(
                SyncConfig.SYNC_INTERVAL_MINUTES, TimeUnit.MINUTES
            )
                .setConstraints(constraints)
                .setBackoffCriteria(
                    BackoffPolicy.EXPONENTIAL,
                    WorkRequest.MIN_BACKOFF_MILLIS,
                    TimeUnit.MILLISECONDS
                )
                .build()

            WorkManager.getInstance(context).enqueueUniquePeriodicWork(
                WORK_NAME,
                ExistingPeriodicWorkPolicy.KEEP,
                request
            )
        }
    }
}
