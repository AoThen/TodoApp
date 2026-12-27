package com.todoapp.data.sync

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.work.ListenableWorker
import androidx.work.testing.TestListenableWorkerBuilder
import com.todoapp.data.local.AppDatabase
import com.todoapp.data.local.Conflict
import com.todoapp.data.local.DeltaChange
import com.todoapp.data.local.SyncMeta
import com.todoapp.data.local.Task
import com.todoapp.data.remote.ApiService
import com.todoapp.data.remote.ClientChange
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.remote.ServerChange
import com.todoapp.data.remote.SyncRequest
import com.todoapp.data.remote.SyncResponse
import io.mockk.coEvery
import io.mockk.coVerify
import io.mockk.every
import io.mockk.mockk
import io.mockk.mockkObject
import io.mockk.slot
import io.mockk.unmockkAll
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import retrofit2.Response

/**
 * DeltaSyncWorker 单元测试。
 *
 * 数据层使用真实 Room 内存库（[AppDatabase.getInMemoryInstance]），以便覆盖
 * [DeltaSyncWorker] 内的 [androidx.room.withTransaction] 事务路径——mockk 松弛桩
 * 无法拦截顶层扩展函数，会永久挂起，故必须用真实库。
 * 仅网络层（RetrofitClient / ApiService）保持 mock，隔离外部依赖。
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class DeltaSyncWorkerTest {

    private lateinit var testDb: AppDatabase
    private lateinit var mockApi: ApiService
    private val context: Context = ApplicationProvider.getApplicationContext()

    private fun jwt(payloadJson: String): String {
        // 真实 JWT payload 是 Base64URL 编码（无 padding），与 JwtUtils 的解码方式保持一致
        val payload = java.util.Base64.getUrlEncoder().encodeToString(payloadJson.toByteArray())
        return "header.$payload.signature"
    }

    private fun validJwt(userId: String = "42"): String = jwt(
        """{"user_id":"$userId","token_type":"access","exp":${System.currentTimeMillis() / 1000 + 3600}}"""
    )

    private val pendingDelta = DeltaChange(
        id = 11,
        localId = "local-1",
        op = "insert",
        payload = """{"localId":"local-1","title":"本地新建","status":"todo","priority":"high"}""",
        clientVersion = 1,
        timestamp = "2026-11-20T00:00:00Z"
    )

    @Before
    fun setUp() {
        testDb = AppDatabase.getInMemoryInstance(context)
        mockkObject(AppDatabase.Companion)
        mockkObject(RetrofitClient)

        // Worker 构造时通过 AppDatabase.getInstance 取库：拦截为内存库，事务可正常执行
        every { AppDatabase.getInstance(any()) } returns testDb

        mockApi = mockk()
        every { RetrofitClient.getApiService(any()) } returns mockApi
        every { RetrofitClient.getAccessToken(any()) } returns validJwt()
    }

    @After
    fun tearDown() {
        testDb.close()
        unmockkAll()
    }

    // ---- 真实库播种 / 断言 helper ----

    private fun seedTask(task: Task) = runBlocking { testDb.taskDao().insertTask(task) }

    private fun seedDelta(delta: DeltaChange) = runBlocking { testDb.deltaQueueDao().insertDelta(delta) }

    private fun taskByLocalId(localId: String): Task? =
        runBlocking { testDb.taskDao().getTaskByLocalId(localId) }

    private fun taskByServerId(serverId: Long): Task? =
        runBlocking { testDb.taskDao().getTaskByServerId("42", serverId) }

    private fun allDeltas(): List<DeltaChange> =
        runBlocking { testDb.deltaQueueDao().getAllDeltas() }

    private fun deltaCount(localId: String, op: String): Int =
        allDeltas().count { it.localId == localId && it.op == op }

    private fun conflicts(): List<Conflict> = runBlocking { testDb.conflictDao().getAllConflicts() }

    private fun syncMeta(): SyncMeta? = runBlocking { testDb.syncMetaDao().getSyncMeta("42") }

    private fun runWorker(): ListenableWorker.Result {
        val worker = TestListenableWorkerBuilder<DeltaSyncWorker>(context).build()
        // CoroutineWorker 的 suspend doWork() 直接返回 Result，无需 ListenableFuture.get()
        return runBlocking { worker.doWork() }
    }

    private fun stubSync(response: Response<SyncResponse>) {
        coEvery { mockApi.sync(any()) } returns response
    }

    private fun syncResponse(
        serverChanges: List<ServerChange> = emptyList(),
        clientChanges: List<ClientChange> = emptyList(),
        conflicts: List<com.todoapp.data.remote.Conflict> = emptyList(),
        lastCursor: Long = 2
    ) = SyncResponse(
        serverChanges = serverChanges,
        clientChanges = clientChanges,
        lastCursor = lastCursor,
        conflicts = conflicts
    )

    @Test
    fun expiredToken_proceedsToSyncForAutoRefresh() {
        // 过期 token 由网络层 401→续期→重试链路统一处理，Worker 不再预检拦截
        every { RetrofitClient.getAccessToken(any()) } returns jwt(
            """{"user_id":"42","token_type":"access","exp":${System.currentTimeMillis() / 1000 - 100}}"""
        )
        // 空队列现在也带游标拉取服务端变更，需要网络层桩
        stubSync(Response.success(syncResponse()))

        assertEquals(ListenableWorker.Result.success(), runWorker())
    }

    @Test
    fun unauthorized_failsWithoutRetry() {
        // 续期失败后的 401 需要重新登录，重试无意义
        seedDelta(pendingDelta)
        stubSync(
            Response.error(
                401,
                """{"error":"未授权"}""".toResponseBody("application/json".toMediaType())
            )
        )

        assertEquals(ListenableWorker.Result.failure(), runWorker())
    }

    @Test
    fun malformedToken_fails() {
        every { RetrofitClient.getAccessToken(any()) } returns "not-a-jwt"

        assertEquals(ListenableWorker.Result.failure(), runWorker())
        coVerify(exactly = 0) { mockApi.sync(any()) }
    }

    @Test
    fun nonAccessToken_fails() {
        every { RetrofitClient.getAccessToken(any()) } returns jwt(
            """{"user_id":"42","token_type":"refresh","exp":${System.currentTimeMillis() / 1000 + 3600}}"""
        )

        assertEquals(ListenableWorker.Result.failure(), runWorker())
        coVerify(exactly = 0) { mockApi.sync(any()) }
    }

    @Test
    fun noPendingDeltas_stillPullsServerChanges() {
        // 空队列不再跳过：带游标（无同步元数据时为 0）拉取其他设备的变更，
        // 否则 Android 变成纯被动设备（只看不改时永远收不到新任务）
        stubSync(Response.success(syncResponse()))

        assertEquals(ListenableWorker.Result.success(), runWorker())
        coVerify(exactly = 1) { mockApi.sync(match { it.changes.isEmpty() && it.lastCursor == 0L }) }
    }

    @Test
    fun apiFailure_retries() {
        seedDelta(pendingDelta)
        stubSync(
            Response.error(
                500,
                """{"error":"服务器内部错误"}""".toResponseBody("application/json".toMediaType())
            )
        )

        assertEquals(ListenableWorker.Result.retry(), runWorker())
    }

    @Test
    fun success_backfillsServerIdAndClearsConfirmedDeltas() {
        seedTask(
            Task(
                id = 5,
                localId = "local-1",
                userId = "42",
                title = "本地新建",
                createdAt = "t",
                updatedAt = "t",
                lastModified = "t"
            )
        )
        seedDelta(pendingDelta)
        stubSync(
            Response.success(
                syncResponse(clientChanges = listOf(ClientChange(localId = "local-1", serverId = 100, op = "insert", serverVersion = 1)))
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        assertEquals(100L, taskByLocalId("local-1")?.serverId)
        // CV 对齐：insert 回执回写服务端确认版本（正常插入 = 1），
        // 使后续 update/delete 的 CV（= 本地 serverVersion）与乐观锁 oldVer 一致
        assertEquals(1, taskByLocalId("local-1")?.serverVersion)
        assertEquals(0, deltaCount("local-1", "insert"))
        coVerify(exactly = 1) { mockApi.sync(any()) }
    }

    @Test
    fun insertReceipt_duplicateBackfillsExistingServerVersion() {
        seedTask(
            Task(
                id = 5,
                localId = "local-1",
                userId = "42",
                title = "本地新建",
                createdAt = "t",
                updatedAt = "t",
                lastModified = "t"
            )
        )
        seedDelta(pendingDelta)
        // 幂等重发：服务端既有任务当前版本为 5，回执 server_version 须回写为 5（而非重置 1）
        stubSync(
            Response.success(
                syncResponse(clientChanges = listOf(ClientChange(localId = "local-1", serverId = 100, op = "insert", reason = "duplicate_insert", serverVersion = 5)))
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        assertEquals(100L, taskByLocalId("local-1")?.serverId)
        assertEquals(5, taskByLocalId("local-1")?.serverVersion)
        assertEquals(0, deltaCount("local-1", "insert"))
    }

    @Test
    fun success_appliesServerChangesWithUpsert() {
        seedTask(
            Task(
                id = 5,
                localId = "local-2",
                serverId = 200,
                userId = "42",
                serverVersion = 3,
                title = "旧标题",
                description = "原描述",
                status = "todo",
                priority = "low",
                createdAt = "t0",
                updatedAt = "t0",
                lastModified = "t0"
            )
        )
        seedDelta(pendingDelta)
        stubSync(
            Response.success(
                syncResponse(
                    serverChanges = listOf(
                        ServerChange(
                            id = 200,
                            serverVersion = 4,
                            title = "服务端新标题",
                            description = null,
                            status = "in_progress",
                            priority = null,
                            dueAt = "2026-12-01",
                            updatedAt = "2026-11-20T02:00:00Z",
                            isDeleted = false
                        ),
                        ServerChange(
                            id = 300,
                            serverVersion = 1,
                            title = "其他设备新建",
                            updatedAt = "2026-11-20T02:00:00Z",
                            isDeleted = false
                        ),
                        ServerChange(
                            id = 400,
                            serverVersion = 2,
                            title = "已删除任务",
                            updatedAt = "2026-11-20T02:00:00Z",
                            isDeleted = true
                        )
                    )
                )
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        // 已存在：服务端非空字段覆盖，空字段保留本地值
        val merged = taskByServerId(200)!!
        assertEquals(200L, merged.serverId)
        assertEquals(4, merged.serverVersion)
        assertEquals("服务端新标题", merged.title)
        assertEquals("原描述", merged.description)
        assertEquals("in_progress", merged.status)
        assertEquals("low", merged.priority)
        assertEquals("2026-12-01", merged.dueAt)
        assertFalse(merged.isDeleted)

        // 本地不存在且未删除：作为其他设备的新建任务插入
        val inserted = taskByServerId(300)!!
        assertEquals("其他设备新建", inserted.title)
        assertEquals("42", inserted.userId)

        // 本地不存在的删除变更：不产生任何写入
        assertNull(taskByServerId(400))
    }

    @Test
    fun success_mergesLocalUnsyncedTaskByLocalId() {
        seedTask(
            Task(
                id = 9,
                localId = "local-ghost",
                userId = "42",
                title = "其他设备新建",
                createdAt = "t0",
                updatedAt = "t0",
                lastModified = "t0"
            )
        )
        seedDelta(pendingDelta)
        stubSync(
            Response.success(
                syncResponse(
                    serverChanges = listOf(
                        ServerChange(
                            id = 300,
                            serverVersion = 1,
                            localId = "local-ghost",
                            title = "其他设备新建",
                            status = "todo",
                            updatedAt = "2026-11-20T02:00:00Z",
                            isDeleted = false
                        )
                    )
                )
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        // local_id 精确匹配的本地未同步任务被合并：采用服务端身份，而不是重复插入
        val merged = taskByLocalId("local-ghost")!!
        assertEquals(300L, merged.serverId)
        assertEquals(1, merged.serverVersion)
        assertEquals("local-ghost", taskByServerId(300)?.localId)
    }

    @Test
    fun success_sameTitleButDifferentLocalId_insertsAsNewTask() {
        seedDelta(pendingDelta)
        stubSync(
            Response.success(
                syncResponse(
                    serverChanges = listOf(
                        ServerChange(
                            id = 300,
                            serverVersion = 1,
                            localId = "srv-other-device",
                            title = "本地新建",
                            status = "todo",
                            updatedAt = "2026-11-20T02:00:00Z",
                            isDeleted = false
                        )
                    )
                )
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        // local_id 不匹配时，即使标题相同也作为新任务插入，不再按标题错误合并
        val inserted = taskByServerId(300)!!
        assertFalse("local-1" == inserted.localId)
    }

    @Test
    fun success_persistsConflictsAndSyncMeta() {
        seedDelta(pendingDelta)
        stubSync(
            Response.success(
                syncResponse(
                    conflicts = listOf(
                        com.todoapp.data.remote.Conflict(
                            localId = "local-1",
                            serverId = 100,
                            reason = "version_conflict",
                            options = listOf("keep_local", "keep_server")
                        )
                    )
                )
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        val conflict = conflicts().single()
        assertEquals("local-1", conflict.localId)
        assertEquals(100L, conflict.serverId)
        assertEquals("version_conflict", conflict.reason)
        assertEquals("keep_local,keep_server", conflict.options)

        val meta = syncMeta()!!
        assertEquals("42", meta.userId)
        assertEquals(2L, meta.lastCursor)
    }

    @Test
    fun syncRequestPayload_isFlatServerFormat() {
        seedDelta(pendingDelta)
        val requestSlot = slot<SyncRequest>()
        stubSync(Response.success(syncResponse()))
        every { RetrofitClient.getAccessToken(any()) } returns validJwt()

        runWorker()

        coVerify { mockApi.sync(capture(requestSlot)) }
        val change = requestSlot.captured.changes.single()
        assertEquals("local-1", change.localId)
        assertEquals("insert", change.op)
        assertEquals(1, change.clientVersion)
        // insert 变更不应携带服务端 id（服务端 insert 只读 title/description/status/priority）
        assertFalse(change.payload.containsKey("id"))
        assertEquals("本地新建", change.payload["title"])
        assertEquals("high", change.payload["priority"])
        assertEquals("todo", change.payload["status"])
    }

    @Test
    fun offlineEdit_deferredUntilInsertAcked() {
        // 离线创建后再编辑：insert 未确认前，update 延迟发送，避免服务端因缺少任务 ID 跳过导致编辑丢失
        val updateDelta = pendingDelta.copy(
            id = 12,
            op = "update",
            payload = """{"localId":"local-1","title":"离线编辑","status":"todo","priority":"high"}""",
            clientVersion = 1
        )
        seedDelta(pendingDelta)
        seedDelta(updateDelta)
        seedTask(
            Task(
                id = 5,
                localId = "local-1",
                userId = "42",
                title = "本地新建",
                createdAt = "t",
                updatedAt = "t",
                lastModified = "t"
            )
        )
        val requestSlot = slot<SyncRequest>()
        stubSync(
            Response.success(
                syncResponse(clientChanges = listOf(ClientChange(localId = "local-1", serverId = 100, op = "insert")))
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        coVerify { mockApi.sync(capture(requestSlot)) }
        // 仅 insert 上传，update 延迟保留在队列中
        assertEquals(1, requestSlot.captured.changes.size)
        assertEquals("insert", requestSlot.captured.changes[0].op)
        assertEquals(0, deltaCount("local-1", "insert"))
        assertEquals(1, deltaCount("local-1", "update"))
    }

    @Test
    fun updateDelta_injectsCurrentServerIdIntoPayload() {
        // 冻结 payload 缺少 serverId 时，以上传时刻本地任务的 serverId 为准注入
        val updateDelta = pendingDelta.copy(
            id = 12,
            op = "update",
            payload = """{"localId":"local-1","title":"在线编辑","status":"done","priority":"high"}""",
            clientVersion = 2
        )
        seedDelta(updateDelta)
        seedTask(
            Task(
                id = 5,
                localId = "local-1",
                serverId = 250,
                userId = "42",
                title = "在线编辑",
                createdAt = "t",
                updatedAt = "t",
                lastModified = "t"
            )
        )
        val requestSlot = slot<SyncRequest>()
        stubSync(
            Response.success(
                syncResponse(clientChanges = listOf(ClientChange(localId = "local-1", serverId = 250, op = "update")))
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        coVerify { mockApi.sync(capture(requestSlot)) }
        val change = requestSlot.captured.changes.single()
        assertEquals("update", change.op)
        assertEquals(250L, change.payload["id"])
        assertEquals(0, deltaCount("local-1", "update"))
    }

    @Test
    fun updateAckWithZeroServerId_softDeletesSyncedTaskLocally() {
        // 服务端已找不到已同步任务（可能被硬删）：本地软删并清理滞留 delta
        val updateDelta = pendingDelta.copy(
            id = 12,
            op = "update",
            payload = """{"localId":"local-1","title":"x"}""",
            clientVersion = 2
        )
        seedDelta(updateDelta)
        seedTask(
            Task(
                id = 5,
                localId = "local-1",
                serverId = 250,
                userId = "42",
                title = "x",
                createdAt = "t",
                updatedAt = "t",
                lastModified = "t"
            )
        )
        stubSync(
            Response.success(
                syncResponse(clientChanges = listOf(ClientChange(localId = "local-1", serverId = 0, op = "update", reason = "not_found")))
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        assertTrue(taskByLocalId("local-1")?.isDeleted ?: false)
        assertEquals(0, deltaCount("local-1", "update"))
    }

    @Test
    fun updateAckWithValidationError_cleansDeltaButKeepsTask() {
        // 服务端拒绝编辑（字段校验失败）：回执真实 server_id>0 + reason=validation_error。
        // 仅清除 delta，任务与本地编辑保留——用户可修正后再次同步
        val updateDelta = pendingDelta.copy(
            id = 12,
            op = "update",
            payload = """{"localId":"local-1","title":"x"}""",
            clientVersion = 2
        )
        seedDelta(updateDelta)
        seedTask(
            Task(
                id = 5,
                localId = "local-1",
                serverId = 250,
                userId = "42",
                title = "x",
                createdAt = "t",
                updatedAt = "t",
                lastModified = "t"
            )
        )
        stubSync(
            Response.success(
                syncResponse(clientChanges = listOf(ClientChange(localId = "local-1", serverId = 250, op = "update", reason = "validation_error")))
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        // 任务不删（旧实现会把校验拒绝误判为任务已删而软删）
        assertFalse(taskByLocalId("local-1")?.isDeleted ?: true)
        assertEquals(0, deltaCount("local-1", "update"))
    }

    @Test
    fun updateAckWithVersionConflict_keepsDeltaForRetry() {
        // 并发版本冲突：服务端拒绝本次写入但任务存在（server_id>0, reason=version_conflict）。
        // 本地编辑不得丢弃：保留 delta 下一轮重发（CV 失配时走智能合并）
        val updateDelta = pendingDelta.copy(
            id = 12,
            op = "update",
            payload = """{"localId":"local-1","title":"x"}""",
            clientVersion = 2
        )
        seedDelta(updateDelta)
        seedTask(
            Task(
                id = 5,
                localId = "local-1",
                serverId = 250,
                userId = "42",
                title = "x",
                createdAt = "t",
                updatedAt = "t",
                lastModified = "t"
            )
        )
        stubSync(
            Response.success(
                syncResponse(clientChanges = listOf(ClientChange(localId = "local-1", serverId = 250, op = "update", reason = "version_conflict")))
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        assertFalse(taskByLocalId("local-1")?.isDeleted ?: true)
        assertEquals(1, deltaCount("local-1", "update"))
    }

    @Test
    fun updateAckWithZeroServerId_keepsDeltaWhenTaskUnsynced() {
        // 本地任务尚未同步（serverId 为空）却收到 update 的 server_id=0 回执：保留 delta，避免丢失离线编辑。
        // 真实库下任务 serverId 始终为空，故仅下发 update 回执（不下发 insert 回执，避免回填 serverId 改变判定）
        val updateDelta = pendingDelta.copy(
            id = 12,
            op = "update",
            payload = """{"localId":"local-1","title":"x"}""",
            clientVersion = 2
        )
        seedDelta(pendingDelta)
        seedDelta(updateDelta)
        seedTask(
            Task(
                id = 5,
                localId = "local-1",
                userId = "42",
                title = "x",
                createdAt = "t",
                updatedAt = "t",
                lastModified = "t"
            )
        )
        stubSync(
            Response.success(
                syncResponse(
                    clientChanges = listOf(
                        ClientChange(localId = "local-1", serverId = 0, op = "update")
                    )
                )
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        assertFalse(taskByLocalId("local-1")?.isDeleted ?: false)
        assertEquals(1, deltaCount("local-1", "update"))
    }

    @Test
    fun serverChanges_skippedWhenLocalMutationsPending() {
        // 本地仍有未确认的修改时，服务端回显（可能为创建时旧值）不得覆盖本地
        val pendingMutationDelta = pendingDelta.copy(
            id = 13,
            localId = "local-2",
            op = "update",
            payload = """{"localId":"local-2","title":"本地较新标题"}""",
            clientVersion = 2,
            timestamp = "2026-11-20T00:00:01Z"
        )
        seedTask(
            Task(
                id = 5,
                localId = "local-2",
                serverId = 200,
                userId = "42",
                serverVersion = 3,
                title = "本地较新标题",
                description = "本地描述",
                status = "in_progress",
                priority = "high",
                createdAt = "t0",
                updatedAt = "t1",
                lastModified = "t1"
            )
        )
        seedDelta(pendingDelta)
        seedDelta(pendingMutationDelta)
        stubSync(
            Response.success(
                syncResponse(
                    serverChanges = listOf(
                        ServerChange(
                            id = 200,
                            serverVersion = 4,
                            title = "服务端旧值",
                            updatedAt = "2026-11-20T02:00:00Z",
                            isDeleted = false
                        )
                    )
                )
            )
        )

        assertEquals(ListenableWorker.Result.success(), runWorker())

        // 服务端旧值未覆盖本地
        val task = taskByServerId(200)!!
        assertEquals("本地较新标题", task.title)
        assertEquals(3, task.serverVersion)
        assertFalse(task.isDeleted)
    }

    @Test
    fun staleDeltaForMissingTask_clearedAndStillPulls() {
        // 本地任务已不存在的滞留 update delta：先就地清理，再带游标拉取其他设备变更
        // （滞留-only 也不再跳过——Android 不是纯被动设备，仍需拉取），故网络层必须有桩
        val updateDelta = pendingDelta.copy(
            id = 12,
            localId = "missing",
            op = "update",
            payload = """{"localId":"missing","title":"x"}""",
            clientVersion = 2
        )
        seedDelta(updateDelta)
        stubSync(Response.success(syncResponse()))

        assertEquals(ListenableWorker.Result.success(), runWorker())

        assertTrue(allDeltas().none { it.id == 12L })
        coVerify(exactly = 1) { mockApi.sync(match { it.changes.isEmpty() && it.lastCursor == 0L }) }
    }
}

    // ---- 任务分类（category_id）回写 ----

    private fun makeTaskWithServer(localId: String, serverId: Long, title: String, categoryId: Long = 0): Task {
        val now = "2026-11-20T00:00:00Z"
        return Task(
            localId = localId,
            serverId = serverId,
            userId = "42",
            serverVersion = 2,
            title = title,
            createdAt = now,
            updatedAt = now,
            lastModified = now,
            categoryId = categoryId
        )
    }

    @Test
    fun serverChange_carriesCategoryId_writtenBackToExistingAndNewTasks() {
        val existing = makeTaskWithServer("local-x", 300, "本地已有", categoryId = 0)
        seedTask(existing)
        val change = ServerChange(
            id = 300,
            serverVersion = 4,
            title = "服务端标题",
            updatedAt = "2026-11-21T00:00:00Z",
            categoryId = 7L
        )
        val newChange = ServerChange(
            id = 301,
            serverVersion = 1,
            title = "他端新建",
            updatedAt = "2026-11-21T00:00:00Z",
            categoryId = 8L
        )
        stubSync(Response.success(syncResponse(serverChanges = listOf(change, newChange))))

        assertEquals(ListenableWorker.Result.success(), runWorker())

        assertEquals(7L, taskByServerId(300)!!.categoryId)
        assertEquals(8L, taskByServerId(301)!!.categoryId)
    }

    @Test
    fun serverChange_zeroCategoryId_overwritesStaleLocalCategory() {
        // 他端删除分类批量归零：本地任务仍挂着旧分类 ID，收到 0 必须覆盖（悬空分类兜底）
        val task = makeTaskWithServer("local-c", 302, "挂旧分类", categoryId = 55)
        seedTask(task)
        val change = ServerChange(
            id = 302,
            serverVersion = 6,
            updatedAt = "2026-11-22T00:00:00Z",
            categoryId = 0L
        )
        stubSync(Response.success(syncResponse(serverChanges = listOf(change))))

        assertEquals(ListenableWorker.Result.success(), runWorker())
        assertEquals(0L, taskByServerId(302)!!.categoryId)
    }

    @Test
    fun refreshCategories_success_replacesLocalCache() {
        val api = com.todoapp.data.remote.CategoryResponse(
            id = 4,
            name = "健身",
            color = "#8b5cf6",
            sortOrder = 3.0
        )
        coEvery { mockApi.getCategories() } returns
            retrofit2.Response.success(listOf(api))
        seedTask(makeTaskWithServer("local-r", 303, "任务"))
        stubSync(Response.success(syncResponse()))

        assertEquals(ListenableWorker.Result.success(), runWorker())

        val cats = runBlocking { testDb.categoryDao().getCategories("42") }
        assertEquals(1, cats.size)
        assertEquals("健身", cats[0].name)
        assertEquals("#8b5cf6", cats[0].color)
    }

    @Test
    fun refreshCategories_failure_isFailSoftAndTaskSyncProceeds() {
        coEvery { mockApi.getCategories() } throws java.io.IOException("offline")
        seedTask(makeTaskWithServer("local-s", 304, "任务"))
        stubSync(Response.success(syncResponse()))

        // 分类拉取失败不阻断任务同步主体
        assertEquals(ListenableWorker.Result.success(), runWorker())
        assertEquals(0, runBlocking { testDb.categoryDao().countByUser("42") })
    }
