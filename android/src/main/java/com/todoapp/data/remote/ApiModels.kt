package com.todoapp.data.remote

import com.google.gson.annotations.SerializedName
import retrofit2.Response
import retrofit2.http.*
import okhttp3.ResponseBody

interface ApiService {
    @POST("auth/login")
    suspend fun login(@Body request: LoginRequest): Response<LoginResponse>

    @POST("auth/refresh")
    suspend fun refreshToken(): Response<RefreshResponse>

    @POST("auth/logout")
    suspend fun logout(): Response<Unit>

    @POST("users/me/password")
    suspend fun changePassword(@Body request: ChangePasswordRequest): Response<ChangePasswordResponse>

    @GET("tasks")
    suspend fun getTasksPage(
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int
    ): Response<TasksPageData>

    @POST("tasks")
    suspend fun createTask(@Body task: CreateTaskRequest): Response<TaskResponse>

    @GET("tasks/{id}")
    suspend fun getTask(@Path("id") id: Long): Response<TaskResponse>

    @PATCH("tasks/{id}")
    suspend fun updateTask(
        @Path("id") id: Long,
        @Body task: UpdateTaskRequest
    ): Response<TaskResponse>

    @DELETE("tasks/{id}")
    suspend fun deleteTask(@Path("id") id: Long): Response<Unit>

    // Category management (online operations; category list is cached locally, can be selected offline too)
    @GET("categories")
    suspend fun getCategories(): Response<List<CategoryResponse>>

    @POST("categories")
    suspend fun createCategory(@Body request: CategoryRequest): Response<CategoryResponse>

    @PATCH("categories/{id}")
    suspend fun renameCategory(@Path("id") id: Long, @Body request: CategoryRequest): Response<CategoryResponse>

    @DELETE("categories/{id}")
    suspend fun deleteCategory(@Path("id") id: Long): Response<DeleteCategoryResponse>

    @POST("sync")
    suspend fun sync(@Body request: SyncRequest): Response<SyncResponse>

    @GET("export")
    suspend fun exportTasks(
        @Query("type") type: String,
        @Query("format") format: String
    ): Response<ResponseBody>

    // Device pairing methods
    @POST("devices/pair/init")
    suspend fun initPairing(
        @Body request: InitPairingRequest
    ): Response<InitPairingResponse>

    @POST("devices/pair")
    suspend fun pairDevice(
        @Body request: PairingRequest
    ): Response<PairingResponse>

    @GET("devices")
    suspend fun getDevices(): Response<DevicesResponse>
}

data class LoginRequest(
    @SerializedName("email") val email: String,
    @SerializedName("password") val password: String
)

data class LoginResponse(
    @SerializedName("access_token") val accessToken: String,
    @SerializedName("refresh_token") val refreshToken: String? = null,
    @SerializedName("expires_in") val expiresIn: Int,
    // 管理员建号/重置密码后置位：客户端须强制改密
    @SerializedName("must_change_password") val mustChangePassword: Boolean = false
)

data class RefreshResponse(
    @SerializedName("access_token") val accessToken: String,
    @SerializedName("expires_in") val expiresIn: Int,
    @SerializedName("must_change_password") val mustChangePassword: Boolean = false
)

data class ChangePasswordRequest(
    @SerializedName("old_password") val oldPassword: String,
    @SerializedName("new_password") val newPassword: String
)

data class ChangePasswordResponse(
    @SerializedName("access_token") val accessToken: String,
    @SerializedName("expires_in") val expiresIn: Int
)

data class TaskResponse(
    @SerializedName("id") val id: Long,
    @SerializedName("title") val title: String,
    @SerializedName("description") val description: String?,
    @SerializedName("status") val status: String,
    @SerializedName("priority") val priority: String?,
    @SerializedName("due_at") val dueAt: String?,
    @SerializedName("created_at") val createdAt: String?,
    @SerializedName("updated_at") val updatedAt: String?,
    @SerializedName("completed_at") val completedAt: String?,
    // 服务端任务版本号：裁决"使用服务器"后回写本地基线 CV，避免下次编辑 CV 落后 oldVer 再触发虚假冲突
    @SerializedName("server_version") val serverVersion: Int? = null,
    @SerializedName("sort_order") val sortOrder: Double? = null,
    @SerializedName("recurrence_type") val recurrenceType: String? = null,
    @SerializedName("recurrence_series_id") val recurrenceSeriesId: String? = null,
    // 任务分类 ID（0 = 未分类）：旧服务端不下发时为 null，客户端保留本地值
    @SerializedName("category_id") val categoryId: Long? = null
)

// 服务端 {success, data} 信封由 EnvelopeUnwrapInterceptor 统一解包，模型直接声明 data 内部结构：
// GET /tasks/{id} 的 data 为 TaskResponse；GET /tasks 的 data 为 TasksPageData
// （404/410 属错误响应，拦截器不解包，调用方按 HTTP code 处理）
data class TasksPageData(
    @SerializedName("tasks") val tasks: List<TaskResponse> = emptyList(),
    @SerializedName("pagination") val pagination: TasksPagination? = null
)

data class TasksPagination(
    @SerializedName("page") val page: Int = 1,
    @SerializedName("page_size") val pageSize: Int = 20,
    @SerializedName("total") val total: Int = 0,
    @SerializedName("pages") val pages: Int = 1
)

data class CreateTaskRequest(
    @SerializedName("title") val title: String,
    @SerializedName("description") val description: String? = null,
    @SerializedName("status") val status: String = "todo",
    @SerializedName("priority") val priority: String? = null,
    @SerializedName("due_at") val dueAt: String? = null,
    @SerializedName("category_id") val categoryId: Long = 0
)

data class UpdateTaskRequest(
    @SerializedName("title") val title: String? = null,
    @SerializedName("description") val description: String? = null,
    @SerializedName("status") val status: String? = null,
    @SerializedName("priority") val priority: String? = null,
    @SerializedName("due_at") val dueAt: String? = null,
    @SerializedName("sort_order") val sortOrder: Double? = null,
    @SerializedName("recurrence_type") val recurrenceType: String? = null,
    @SerializedName("recurrence_series_id") val recurrenceSeriesId: String? = null,
    // 显式携带才更新（0 = 归未分类）；旧客户端/未携带时省略该字段
    @SerializedName("category_id") val categoryId: Long? = null
)

// 用户自定义分类（工作/生活/其他…）：在线管理 + 本地缓存
data class CategoryResponse(
    @SerializedName("id") val id: Long,
    @SerializedName("name") val name: String,
    @SerializedName("color") val color: String?,
    @SerializedName("sort_order") val sortOrder: Double? = 0.0
)

data class CategoryRequest(
    @SerializedName("name") val name: String
)

data class DeleteCategoryResponse(
    @SerializedName("status") val status: String?,
    @SerializedName("tasks_reassigned") val tasksReassigned: Int = 0
)

data class SyncRequest(
    // per-user 单调变更序列游标（0 = 尚无基线，服务端拉全量历史）
    @SerializedName("last_cursor") val lastCursor: Long,
    @SerializedName("changes") val changes: List<DeltaChangeRequest>
)

data class DeltaChangeRequest(
    @SerializedName("local_id") val localId: String,
    @SerializedName("op") val op: String,
    @SerializedName("payload") val payload: Map<String, Any>,
    @SerializedName("client_version") val clientVersion: Int
)

data class SyncResponse(
    @SerializedName("server_changes") val serverChanges: List<ServerChange>,
    @SerializedName("client_changes") val clientChanges: List<ClientChange>,
    // 服务端变更序列水位：下一轮同步原样回传
    @SerializedName("last_cursor") val lastCursor: Long,
    @SerializedName("conflicts") val conflicts: List<Conflict>,
    // 增量拉取是否还有后续页（单页上限 1000）：true 时须用 lastCursor 续拉，
    // 否则大量变更要等下个周期任务（≥15 分钟）才可见
    @SerializedName("has_more") val hasMore: Boolean = false
)

data class ServerChange(
    @SerializedName("id") val id: Long,
    @SerializedName("server_version") val serverVersion: Int,
    // 服务端任务的 local_id：用于精确匹配本地离线创建的同源任务
    @SerializedName("local_id") val localId: String? = null,
    // 以下字段服务端在 update/delete 场景可能不下发，需可空并在客户端做合并兜底
    @SerializedName("title") val title: String? = null,
    @SerializedName("description") val description: String? = null,
    @SerializedName("status") val status: String? = null,
    @SerializedName("priority") val priority: String? = null,
    @SerializedName("due_at") val dueAt: String? = null,
    @SerializedName("completed_at") val completedAt: String? = null,
    @SerializedName("updated_at") val updatedAt: String,
    @SerializedName("is_deleted") val isDeleted: Boolean = false,
    @SerializedName("sort_order") val sortOrder: Double? = null,
    @SerializedName("recurrence_type") val recurrenceType: String? = null,
    @SerializedName("recurrence_series_id") val recurrenceSeriesId: String? = null,
    // 任务分类 ID（0 = 未分类）；旧服务端不下发时为 null，客户端保留本地值
    @SerializedName("category_id") val categoryId: Long? = null
)

data class ClientChange(
    @SerializedName("local_id") val localId: String,
    @SerializedName("server_id") val serverId: Long,
    @SerializedName("op") val op: String,
    // 拒绝原因：validation_error=内容校验失败，not_found=任务不存在，
    // already_deleted=已软删，missing_id=payload 缺服务端ID（insert 未确认即产生 update）
    @SerializedName("reason") val reason: String? = null,
    // 服务端确认后的任务版本（insert 回执携带）：回写本地 serverVersion，
    // 使后续 update 的 CV（= 本地 serverVersion）与 optimistic lock 对齐，避免虚假冲突
    @SerializedName("server_version") val serverVersion: Int? = null
)

data class Conflict(
    @SerializedName("local_id") val localId: String,
    @SerializedName("server_id") val serverId: Long,
    @SerializedName("reason") val reason: String,
    // 冲突裁决时的服务端版本（intelligent_merge 为合并后版本）：
    // "保留本地"重放 delta 时作 client_version，避免 CV 与 oldVer 失配反复产生虚假冲突
    @SerializedName("server_version") val serverVersion: Int? = null,
    // 服务端冲突响应可能不下发 options，需可空避免 Gson 填 null 触发 NPE
    @SerializedName("options") val options: List<String>? = null,
    // 字段级冲突明细（与网页端 ConflictsModal 渲染口径一致）：旧服务端不下发时为 null
    @SerializedName("conflicts") val conflicts: List<FieldConflict>? = null
)

// 字段级冲突明细：服务器值 vs 本地值，供冲突页展示逐字段差异
data class FieldConflict(
    @SerializedName("field_name") val fieldName: String,
    @SerializedName("server_value") val serverValue: Any?,
    @SerializedName("client_value") val clientValue: Any?
)

// Device pairing data classes
data class PairingRequest(
    @SerializedName("key") val key: String,
    @SerializedName("device_type") val deviceType: String,
    @SerializedName("device_id") val deviceId: String,
    @SerializedName("client_public_key") val clientPublicKey: String
)

data class PairingResponse(
    @SerializedName("status") val status: String,
    @SerializedName("device_id") val deviceId: String?,
    @SerializedName("server_url") val serverUrl: String?,
    @SerializedName("wrapped_key") val wrappedKey: String?,
    @SerializedName("server_public_key") val serverPublicKey: String?,
    @SerializedName("nonce") val nonce: String?,
    @SerializedName("key_exchange") val keyExchange: String?,
    // T1 内网直连：管理员已配置控制面与密钥池时配对成功即下发；旧服务端无此字段（null）
    @SerializedName("tailnet") val tailnet: TailnetPairingConfig? = null
)

/**
 * 内网直连下发配置（信封加密）：控制面地址 + 一次性 AuthKey 的 JSON 明文经客户端
 * 临时公钥包装，字段与设备密钥信封同构；客户端解包后才能拿到 control_url/auth_key。
 */
data class TailnetPairingConfig(
    @SerializedName("wrapped_config") val wrappedConfig: String?,
    @SerializedName("server_public_key") val serverPublicKey: String?,
    @SerializedName("nonce") val nonce: String?,
    @SerializedName("key_exchange") val keyExchange: String? = null
)

data class InitPairingRequest(
    @SerializedName("device_type") val deviceType: String,
    @SerializedName("device_id") val deviceId: String?
)

data class InitPairingResponse(
    @SerializedName("key") val key: String,
    @SerializedName("device_id") val deviceId: String,
    @SerializedName("server_url") val serverUrl: String,
    @SerializedName("expires_at") val expiresAt: String
)

data class Device(
    @SerializedName("id") val id: Long,
    @SerializedName("device_type") val deviceType: String,
    @SerializedName("device_id") val deviceId: String,
    @SerializedName("server_url") val serverUrl: String,
    @SerializedName("paired_at") val pairedAt: String,
    @SerializedName("last_seen") val lastSeen: String,
    @SerializedName("is_active") val isActive: Boolean
)

data class DevicesResponse(
    @SerializedName("devices") val devices: List<Device>,
    @SerializedName("count") val count: Int
)
