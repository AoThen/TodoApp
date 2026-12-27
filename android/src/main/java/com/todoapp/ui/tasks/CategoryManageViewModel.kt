package com.todoapp.ui.tasks

import android.content.Context
import com.todoapp.data.local.Category
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.repository.TaskRepository
import com.todoapp.utils.DateTimeUtils
import com.todoapp.utils.Result
import dagger.hilt.android.lifecycle.HiltViewModel
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject

/**
 * 分类管理（在线操作）：新增 / 更名 / 删除。
 * 服务端成功后即时刷新本地缓存（任务删除分类时本地同步归零），与"在线管理 + 本地缓存"策略一致。
 */
@HiltViewModel
class CategoryManageViewModel @Inject constructor(
    private val taskRepository: TaskRepository,
    @ApplicationContext private val context: Context
) : androidx.lifecycle.ViewModel() {

    private val _categories = MutableStateFlow<List<Category>>(emptyList())
    val categories: StateFlow<List<Category>> = _categories.asStateFlow()

    private val _busy = MutableStateFlow(false)
    val busy: StateFlow<Boolean> = _busy.asStateFlow()

    private val _error = MutableStateFlow<String?>(null)
    val error: StateFlow<String?> = _error.asStateFlow()

    /** 载入当前身份的分类缓存（挂起；fragment 在 lifecycleScope 内调用） */
    suspend fun load(): List<Category> {
        val list = taskRepository.getCategoriesForCurrent()
        _categories.value = list
        return list
    }

    private suspend fun currentUserId(): String = taskRepository.currentUserId()

    suspend fun add(name: String): Result<Unit> {
        return Result.runCatching {
            val trimmed = name.trim()
            require(trimmed.isNotEmpty()) { "分类名称不能为空" }
            _busy.value = true
            try {
                val userId = currentUserId()
                val api = RetrofitClient.getApiService(context)
                val resp = api.createCategory(com.todoapp.data.remote.CategoryRequest(trimmed))
                if (!resp.isSuccessful || resp.body() == null) {
                    throw IllegalStateException(errorMessage(resp))
                }
                applyServerList(userId, api)
                _categories.value = taskRepository.getCategories(userId)
            } finally {
                _busy.value = false
            }
        }
    }

    suspend fun rename(id: Long, name: String): Result<Unit> {
        return Result.runCatching {
            val trimmed = name.trim()
            require(trimmed.isNotEmpty()) { "分类名称不能为空" }
            _busy.value = true
            try {
                val userId = currentUserId()
                val api = RetrofitClient.getApiService(context)
                val resp = api.renameCategory(id, com.todoapp.data.remote.CategoryRequest(trimmed))
                if (!resp.isSuccessful || resp.body() == null) {
                    throw IllegalStateException(errorMessage(resp))
                }
                applyServerList(userId, api)
                _categories.value = taskRepository.getCategories(userId)
            } finally {
                _busy.value = false
            }
        }
    }

    /** 删除：服务端归零其下任务（随变更序列下发他端）；本地缓存与任务同步归零，不等下轮同步 */
    suspend fun delete(id: Long): Result<Unit> {
        return Result.runCatching {
            _busy.value = true
            try {
                val userId = currentUserId()
                val api = RetrofitClient.getApiService(context)
                val resp = api.deleteCategory(id)
                if (!resp.isSuccessful) {
                    throw IllegalStateException(errorMessage(resp))
                }
                applyServerList(userId, api)
                taskRepository.zeroTaskCategoryId(userId, id)
                _categories.value = taskRepository.getCategories(userId)
            } finally {
                _busy.value = false
            }
        }
    }

    /** 服务端错误消息（ErrorResponse 的 error 键）；解析失败回退 HTTP 状态码 */
    private fun errorMessage(resp: retrofit2.Response<*>): String {
        val body = resp.errorBody()?.string()
        if (body != null) {
            try {
                val msg = org.json.JSONObject(body).optString("error")
                if (msg.isNotBlank()) return msg
            } catch (_: Exception) {
                // 非 JSON 错误体，走回退
            }
        }
        return "HTTP ${resp.code()}"
    }

    /** 服务端分类全量回写本地缓存（与 DeltaSyncWorker.refreshCategories 同一口径） */
    private suspend fun applyServerList(userId: String, api: com.todoapp.data.remote.ApiService) {
        val listResp = api.getCategories()
        if (listResp.isSuccessful) {
            val now = DateTimeUtils.getCurrentTimestamp()
            taskRepository.refreshLocalCategories(
                userId,
                (listResp.body() ?: emptyList()).map {
                    Category(it.id, userId, it.name, it.color ?: "", it.sortOrder ?: 0.0, now, now)
                }
            )
        }
    }
}
