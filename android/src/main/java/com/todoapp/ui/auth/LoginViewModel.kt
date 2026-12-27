package com.todoapp.ui.auth

import android.content.Context
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.todoapp.R
import com.todoapp.config.AppConfig
import com.todoapp.data.remote.ChangePasswordRequest
import com.todoapp.data.remote.LoginRequest
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.repository.TaskRepository
import com.todoapp.data.sync.GuestTaskReconciler
import com.todoapp.utils.JwtUtils
import com.todoapp.utils.Result
import dagger.hilt.android.lifecycle.HiltViewModel
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import javax.inject.Inject

data class LoginFormState(
    val emailError: String? = null,
    val passwordError: String? = null,
    val isFormValid: Boolean = false
)

sealed class LoginState {
    object Idle : LoginState()
    object Loading : LoginState()
    data class Success(val token: String, val mustChangePassword: Boolean = false) : LoginState()
    data class Error(val message: String) : LoginState()
}

data class ChangePasswordState(
    val submitting: Boolean = false,
    val error: String? = null
)

@HiltViewModel
class LoginViewModel @Inject constructor(
    @ApplicationContext private val context: Context,
    private val taskRepository: TaskRepository,
    private val guestTaskReconciler: GuestTaskReconciler
) : ViewModel() {

    private val _loginState = MutableStateFlow<LoginState>(LoginState.Idle)
    val loginState: StateFlow<LoginState> = _loginState.asStateFlow()

    private val _changePasswordState = MutableStateFlow(ChangePasswordState())
    val changePasswordState: StateFlow<ChangePasswordState> = _changePasswordState.asStateFlow()

    private val _formState = MutableStateFlow(LoginFormState())
    val formState: StateFlow<LoginFormState> = _formState.asStateFlow()

    fun login(email: String, password: String) {
        viewModelScope.launch {
            _loginState.value = LoginState.Loading

            // runCatching 作用域内捕获标记，供 onSuccess 使用（loginResponse 仅块内可见）
            var issuedMustChange = false
            val result = Result.runCatching {
                // 动态解析：切换服务器后立刻指向新地址，避免持有旧服务端的接口实例
                val response = RetrofitClient.getApiService(context).login(
                    LoginRequest(
                        email = email,
                        password = password
                    )
                )

                if (!response.isSuccessful) {
                    val errorBody = response.errorBody()?.string()
                    throw Exception(parseErrorMessage(errorBody))
                }

                val loginResponse = response.body() ?: throw Exception(
                    context.getString(R.string.login_response_empty)
                )

                RetrofitClient.saveAccessToken(context, loginResponse.accessToken)
                loginResponse.refreshToken?.let { refreshToken ->
                    RetrofitClient.saveRefreshToken(context, refreshToken)
                }
                // 记录登录邮箱，供首页问候语展示
                AppConfig.setUserEmail(context, email)

                // 游客模式任务并入登录账号：迁移归属并保留待同步队列，联网后自动上传。
                // 对账去重：与服务端已有任务内容一致的离线新增直接认领，不再重复上传。
                // 迁移/对账失败不阻断登录，仅影响本次合并
                if (AppConfig.isGuestMode(context)) {
                    val userId = JwtUtils.parseUserId(loginResponse.accessToken)
                    taskRepository.migrateGuestTasks(userId)
                    guestTaskReconciler.reconcile()
                    AppConfig.setGuestMode(context, false)
                }

                // 分类缓存：每次登录刷新服务端分类全量缓存；
                // 游客并入时顺带把游客任务的分类按名称映射到服务端分类（未命中归"未分类"）。
                // fail-soft：失败不阻断登录（DeltaSyncWorker 下一轮会再刷）
                taskRepository.onLoginCategories(JwtUtils.parseUserId(loginResponse.accessToken))

                issuedMustChange = loginResponse.mustChangePassword
                loginResponse.accessToken
            }

            result.onSuccess { token ->
                _loginState.value = LoginState.Success(token, issuedMustChange)
            }.onError { e ->
                _loginState.value = LoginState.Error(e.message ?: context.getString(R.string.login_failed))
            }
        }
    }

    /** 强制改密：成功后保存新访问令牌并发出 Success（无需再改密），由登录观察逻辑完成导航 */
    fun changePassword(oldPassword: String, newPassword: String) {
        viewModelScope.launch {
            _changePasswordState.value = ChangePasswordState(submitting = true)
            val result = Result.runCatching {
                val response = RetrofitClient.getApiService(context).changePassword(
                    ChangePasswordRequest(oldPassword, newPassword)
                )
                if (!response.isSuccessful) {
                    val errorBody = response.errorBody()?.string()
                    throw Exception(parseErrorMessage(errorBody))
                }
                val body = response.body() ?: throw Exception(
                    context.getString(R.string.login_response_empty)
                )
                RetrofitClient.saveAccessToken(context, body.accessToken)
                body.accessToken
            }
            result.onSuccess { token ->
                _changePasswordState.value = ChangePasswordState()
                // 改密成功即强制标记清零：复用登录成功导航（配对检查/通知权限等）
                _loginState.value = LoginState.Success(token, mustChangePassword = false)
            }.onError { e ->
                _changePasswordState.value = ChangePasswordState(
                    error = e.message ?: context.getString(R.string.change_password_failed)
                )
            }
        }
    }

    fun validateEmail(email: String) {
        val currentState = _formState.value
        val emailError = when {
            email.isBlank() -> context.getString(R.string.login_email_empty)
            !isValidEmail(email) -> context.getString(R.string.login_email_invalid)
            else -> null
        }

        _formState.value = currentState.copy(
            emailError = emailError,
            isFormValid = emailError == null && currentState.passwordError == null
        )
    }

    fun validatePassword(password: String) {
        val currentState = _formState.value
        val passwordError = when {
            password.isBlank() -> context.getString(R.string.login_password_empty)
            password.length < 6 -> context.getString(R.string.login_password_short)
            else -> null
        }

        _formState.value = currentState.copy(
            passwordError = passwordError,
            isFormValid = passwordError == null && currentState.emailError == null
        )
    }

    fun validateForm(email: String, password: String) {
        val emailError = when {
            email.isBlank() -> context.getString(R.string.login_email_empty)
            !isValidEmail(email) -> context.getString(R.string.login_email_invalid)
            else -> null
        }

        val passwordError = when {
            password.isBlank() -> context.getString(R.string.login_password_empty)
            password.length < 6 -> context.getString(R.string.login_password_short)
            else -> null
        }

        _formState.value = LoginFormState(
            emailError = emailError,
            passwordError = passwordError,
            isFormValid = emailError == null && passwordError == null
        )
    }

    private fun isValidEmail(email: String): Boolean {
        return android.util.Patterns.EMAIL_ADDRESS.matcher(email).matches()
    }

    private fun parseErrorMessage(errorBody: String?): String {
        return try {
            if (errorBody != null) {
                val gson = com.google.gson.Gson()
                val errorMap = gson.fromJson(errorBody, Map::class.java)
                // 服务端 ErrorResponse 信封错误键为 "error"（旧客户端兼容 "message"）
                (errorMap["error"] ?: errorMap["message"]) as? String ?: context.getString(R.string.login_failed)
            } else {
                context.getString(R.string.login_failed)
            }
        } catch (e: Exception) {
            context.getString(R.string.login_failed)
        }
    }
}
