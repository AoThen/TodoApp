package com.todoapp.ui.conflicts

import android.content.Context
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.todoapp.data.local.Conflict
import com.todoapp.data.local.ConflictDao
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.remote.TaskResponse
import com.todoapp.data.repository.TaskRepository
import com.todoapp.utils.Result
import dagger.hilt.android.lifecycle.HiltViewModel
import dagger.hilt.android.qualifiers.ApplicationContext
import javax.inject.Inject
import kotlinx.coroutines.launch
import retrofit2.Response

/**
 * 冲突解决视图模型：消费 DeltaSyncWorker 落库的冲突记录，提供"保留本地 / 使用服务器"两种裁决。
 * 与网页端 ConflictsModal 语义对齐：
 * - 保留本地：把本地当前字段作为 update delta 重新入队，等待下一轮同步上传
 * - 使用服务器：拉取服务端最新内容覆盖本地并清理滞留增量；任务已删（404/410）则本地软删
 */
@HiltViewModel
class ConflictListViewModel @Inject constructor(
    @ApplicationContext private val context: Context,
    private val conflictDao: ConflictDao,
    private val taskRepository: TaskRepository
) : ViewModel() {

    // 懒加载：RetrofitClient.getApiService 会构造 PersistentCookieJar（release 下安全存储
    // 不可用时 fail-closed 抛 IllegalStateException），急切初始化会让"打开页面"就崩；
    // 延迟到真正"使用服务器"裁决时再触发，异常由 resolveUseServer 的既有 catch 接住
    private val apiService by lazy { RetrofitClient.getApiService(context) }

    /** 待解决冲突列表 */
    suspend fun loadConflicts(): List<Conflict> = conflictDao.getAllConflicts()

    /** 冲突数量（任务列表横幅显隐） */
    suspend fun conflictCount(): Int = conflictDao.countConflicts()

    /** 保留本地版本：本地当前字段作为 update delta 重新入队（CV 取冲突记录的服务端版本），随后清理冲突记录 */
    fun resolveKeepLocal(conflict: Conflict, onDone: () -> Unit) {
        viewModelScope.launch {
            taskRepository.requeueLocalEdit(conflict.localId, conflict.serverVersion)
            // 无论本地入队成功与否都清理冲突记录：裁决已完成，滞留 delta 由下一轮同步兜底
            conflictDao.deleteConflict(conflict.id)
            onDone()
        }
    }

    /**
     * 使用服务器版本：拉取服务端最新内容覆盖本地并清理滞留增量；
     * 404/410 表示服务端已删除，本地软删；其他失败保留冲突记录供重试。
     * 服务端 GET /tasks/{id} 经 {success,data} 信封包裹，需解包 data（404/410 时 data 为 null）。
     */
    fun resolveUseServer(conflict: Conflict, onDone: () -> Unit, onError: (String) -> Unit) {
        viewModelScope.launch {
            if (conflict.serverId <= 0L) {
                // 无服务端 ID（如删除类冲突）：直接清理冲突记录
                conflictDao.deleteConflict(conflict.id)
                onDone()
                return@launch
            }
            val resp: Response<TaskResponse> = try {
                apiService.getTask(conflict.serverId)
            } catch (e: Exception) {
                onError(e.message ?: "网络错误")
                return@launch
            }
            when (val code = resp.code()) {
                404, 410 -> {
                    // 服务端已删除：本地软删并清滞留 delta，与其他设备删除语义一致
                    taskRepository.softDeleteTaskForConflict(conflict.localId)
                    conflictDao.deleteConflict(conflict.id)
                    onDone()
                }
                else -> {
                    // EnvelopeUnwrapInterceptor 已解包 {success,data}：2xx 时 body 即 data 内部的 TaskResponse；
                    // 4xx/5xx 为错误响应不解包，body 为 null
                    val server = resp.body()
                    if (server == null) {
                        if (code in 200..299) {
                            // 2xx 但无数据（不应发生）：以本地版本为准，清理冲突记录
                            conflictDao.deleteConflict(conflict.id)
                            onDone()
                        } else {
                            // 网络/5xx：保留冲突记录，用户可重试
                            onError("获取服务器版本失败，冲突保留")
                        }
                    } else {
                        when (val r = taskRepository.applyServerTask(conflict.localId, server)) {
                            is Result.Success -> {
                                conflictDao.deleteConflict(conflict.id)
                                onDone()
                            }
                            else -> {
                                // Error（应用失败）或 Loading（实际不会返回）：保留冲突记录供重试
                                onError("应用服务器版本失败")
                            }
                        }
                    }
                }
            }
        }
    }

    fun clearAll() {
        viewModelScope.launch {
            conflictDao.deleteAllConflicts()
        }
    }
}
