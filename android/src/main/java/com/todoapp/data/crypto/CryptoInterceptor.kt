package com.todoapp.data.crypto

import android.content.Context
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody

class CryptoInterceptor private constructor(context: Context) : Interceptor {

    /**
     * 本地加密/解密故障：与"服务端 5xx"语义区分开。
     * 网络层抛出后同步任务须按终端失败处理（本地密钥状态不会自行恢复，
     * 指数退避重试无意义），引导用户重新配对设备获取新密钥。
     *
     * 契约：所有经 Retrofit 走本拦截器的调用方必须捕获该异常——仓库层已有的
     * catch (e: Exception) 统一降级为领域失败可直接覆盖；同步 Worker 另行显式捕获
     * 并标记终端失败（不退避）。未捕获穿透到协程边界将导致崩溃，新增调用点须注意。
     */
    class LocalCryptoException(message: String, cause: Throwable? = null) : RuntimeException(message, cause)

    private val keyStorage = KeyStorage
    private var encryptionKey: String? = null
    private val context: Context = context.applicationContext

    init {
        keyStorage.init()
        refreshKey()
    }

    fun refreshKey() {
        encryptionKey = keyStorage.getKey(context)
    }

    override fun intercept(chain: Interceptor.Chain): Response {
        val originalRequest = chain.request()
        val key = encryptionKey

        val path = originalRequest.url.encodedPath
        val method = originalRequest.method
        val shouldEncrypt = shouldEncryptPath(path, method)

        // 统一携带设备标识，服务端据此选择该设备密钥
        val request = withDeviceHeader(originalRequest)

        if (key.isNullOrEmpty()) {
            // fail-closed：需要加密的接口在缺少设备密钥时直接失败，绝不降级为明文
            if (shouldEncrypt) {
                return createErrorResponse(chain, "设备未配对或密钥不可用")
            }
            return chain.proceed(request)
        }

        if (shouldEncrypt && originalRequest.header("X-Encrypted") == null) {
            val originalBody = originalRequest.body ?: return chain.proceed(request)

            val originalBodyBytes = bufferRequest(originalBody)
            val bodyString = originalBodyBytes.clone().toString(Charsets.UTF_8)

            if (bodyString.isNotEmpty()) {
                try {
                    val encryptedBody = AesGcmManager.encrypt(bodyString, key)
                    val newBody = encryptedBody.toRequestBody("application/octet-stream".toMediaType())

                    val newRequest = request.newBuilder()
                        .header("X-Encrypted", "true")
                        .header("X-Accept-Encrypted", "true")
                        .method(originalRequest.method, newBody)
                        .build()

                    return proceedWithDecryption(chain, newRequest, key)
                } catch (e: Exception) {
                    // 本地加密故障上抛专用异常：不再伪造 500 响应，
                    // 调用方据此区分"本机密钥故障"与"服务端错误"
                    throw LocalCryptoException("Encryption failed", e)
                }
            }
        }

        if (originalRequest.header("X-Accept-Encrypted") == "true") {
            return proceedWithDecryption(chain, request, key)
        }

        return chain.proceed(request)
    }

    private fun withDeviceHeader(request: okhttp3.Request): okhttp3.Request {
        val deviceId = getDeviceId()
        if (deviceId.isEmpty() || request.header("X-Device-ID") != null) {
            return request
        }
        return request.newBuilder().header("X-Device-ID", deviceId).build()
    }

    private fun getDeviceId(): String {
        return try {
            val prefs = context.getSharedPreferences("TodoAppPrefs", Context.MODE_PRIVATE)
            val existing = prefs.getString("device_id", null)
            if (!existing.isNullOrEmpty()) {
                return existing
            }
            val id = android.provider.Settings.Secure.getString(
                context.contentResolver,
                android.provider.Settings.Secure.ANDROID_ID
            ) ?: ""
            if (id.isNotEmpty()) {
                prefs.edit().putString("device_id", id).apply()
            }
            id
        } catch (e: Exception) {
            ""
        }
    }

    private fun proceedWithDecryption(chain: Interceptor.Chain, request: okhttp3.Request, key: String): Response {
        val response = chain.proceed(request)

        if (response.header("X-Encrypted") != "true") {
            return response
        }

        val responseBody = response.body ?: return response
        val responseBytes = bufferResponse(responseBody)

        try {
            val decrypted = AesGcmManager.decryptBytes(responseBytes, key)
            val decryptedString = String(decrypted, Charsets.UTF_8)

            return response.newBuilder()
                .body(decryptedString.toResponseBody("application/json".toMediaType()))
                .removeHeader("X-Encrypted")
                .build()
        } catch (e: Exception) {
            // 服务端响应解密失败：设备密钥与服务端包装密钥不一致（如误删本地密钥后重配新设备），
            // 与加密路径同样上抛专用异常而非伪造 500
            throw LocalCryptoException("Decryption failed", e)
        }
    }

    private fun bufferRequest(body: okhttp3.RequestBody): ByteArray {
        val buffer = okio.Buffer()
        body.writeTo(buffer)
        return buffer.readByteArray()
    }

    private fun bufferResponse(body: okhttp3.ResponseBody): ByteArray {
        return body.byteStream().readBytes()
    }

    private fun shouldEncryptPath(path: String, method: String): Boolean {
        // 与服务端 EncryptionMiddleware.ShouldEncrypt 语义严格对齐：
        // 仅 /sync 与 /tasks 的非 GET 请求加密；
        // auth、devices（配对）、admin、export、GET 查询等一律明文（服务端不解密这些路径）
        val isSyncOrTasks = path.endsWith("/sync") || path.contains("/tasks")
        return isSyncOrTasks && method != "GET"
    }

    private fun createErrorResponse(chain: Interceptor.Chain, message: String): Response {
        return Response.Builder()
            .protocol(Protocol.HTTP_1_1)
            .code(500)
            .message("Encryption Error")
            .body("{\"error\":\"$message\"}".toResponseBody("application/json".toMediaType()))
            .request(chain.request())
            .build()
    }

    companion object {
        @Volatile
        private var instance: CryptoInterceptor? = null

        fun getInstance(context: Context): CryptoInterceptor {
            return instance ?: synchronized(this) {
                instance ?: CryptoInterceptor(context).also { instance = it }
            }
        }
    }
}
