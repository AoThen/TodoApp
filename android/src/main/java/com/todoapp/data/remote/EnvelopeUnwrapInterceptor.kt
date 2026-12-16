package com.todoapp.data.remote

import com.google.gson.Gson
import com.google.gson.JsonObject
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody

/**
 * 服务端响应信封解包拦截器。
 *
 * 契约：服务端除 /sync 外，所有业务端点经 response.SuccessResponse 统一包裹为
 * {success, data}（错误为 {success:false, error}）。客户端模型一律按 data 内部的
 * "内容模型"声明（如 LoginResponse/TaskResponse/InitPairingResponse），本拦截器在
 * 2xx 且 body 顶层同时含 success 与 data 键时，将 body 解包为 data，使 Gson 直接
 * 解析内容模型。
 *
 * 安全跳过（保持原 body 不变）：
 * - /sync 等顶层响应（无 success/data 键）；
 * - 非 2xx 错误响应（{success:false,error}，无 data 键）交由调用方按 code 处理；
 * - data 为 null 或缺失、JSON 解析异常时，退回原 body，绝不吞掉原始响应。
 *
 * 必须挂载在加密拦截器之外（链最外层）：CryptoInterceptor 解密后才能拿到 JSON 文本，
 * 本拦截器在其解密的响应上再做信封解包。
 */
class EnvelopeUnwrapInterceptor : Interceptor {

    private val gson = Gson()

    override fun intercept(chain: Interceptor.Chain): Response {
        val response = chain.proceed(chain.request())
        if (!response.isSuccessful) return response

        val body = response.body ?: return response
        val originalType = body.contentType()
        // 仅对 JSON 响应做信封解包；流式/二进制（如 /export 导出）原样返回，避免破坏
        val mediaType = originalType?.toString().orEmpty()
        if ("json" !in mediaType) {
            return response
        }
        // 读取并消耗 body；下方无论是否解包都需重建 body
        val text = body.string()

        val unwrapped = try {
            val obj = gson.fromJson(text, JsonObject::class.java)
            // 精确匹配服务端 SuccessResponse 固定形状 {success:true, data:...}；
            // 两键须同时存在才解包，避免误伤"恰好含 data 键但非信封"的对象
            val data = if (obj != null && obj.has("success") && obj.has("data")) obj.get("data") else null
            if (data != null && !data.isJsonNull) data.toString() else null
        } catch (e: Exception) {
            null
        }

        val out = unwrapped ?: text
        return response.newBuilder()
            .body(out.toResponseBody(originalType ?: "application/json".toMediaType()))
            .build()
    }
}
