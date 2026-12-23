package com.todoapp.ui.pairing

import android.provider.Settings
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.todoapp.R
import com.todoapp.config.AppConfig
import com.todoapp.data.crypto.EcdhKeyWrap
import com.todoapp.data.crypto.KeyStorage
import com.todoapp.data.notify.NotificationSocketController
import com.todoapp.data.pairing.PairingDataParser
import com.todoapp.data.pairing.PairingParseResult
import com.todoapp.data.remote.InitPairingRequest
import com.todoapp.data.remote.PairingRequest
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.tailnet.TailnetManager
import com.todoapp.data.tailnet.TailnetSettings
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import javax.inject.Inject

sealed class PairingState {
    object Idle : PairingState()
    object Loading : PairingState()
    data class Success(val message: String) : PairingState()
    data class Error(val message: String) : PairingState()
}

@HiltViewModel
class PairingViewModel @Inject constructor() : ViewModel() {

    private var _pairingState = MutableStateFlow<PairingState>(PairingState.Idle)
    val pairingState: StateFlow<PairingState> = _pairingState.asStateFlow()

    fun pairDevice(qrData: String, context: android.content.Context) {
        viewModelScope.launch {
            _pairingState.value = PairingState.Loading

            val parseResult = PairingDataParser.parse(qrData)
            if (parseResult !is PairingParseResult.Success) {
                _pairingState.value = PairingState.Error(
                    context.getString(R.string.pairing_invalid_qr)
                )
                return@launch
            }

            val pairingData = parseResult.data
            val deviceId = resolveDeviceId(context)
            if (deviceId.isEmpty()) {
                _pairingState.value = PairingState.Error(
                    context.getString(R.string.pairing_failed) + ": 无法获取设备ID"
                )
                return@launch
            }

            var pairingKey = pairingData.key
            var serverUrl = pairingData.server!!

            try {
                if (pairingKey.isNullOrEmpty()) {
                    val initResponse = RetrofitClient.getPairingApiService(context, serverUrl)
                        .initPairing(InitPairingRequest("android", deviceId))
                    val initBody = initResponse.body()
                    if (!initResponse.isSuccessful || initBody == null) {
                        _pairingState.value = PairingState.Error(
                            context.getString(R.string.pairing_failed) + ": 无法获取配对密钥"
                        )
                        return@launch
                    }
                    pairingKey = initBody.key
                    serverUrl = initBody.serverUrl.ifBlank { serverUrl }
                }

                val clientKey = EcdhKeyWrap.generateClientKeyPair()
                val pairResponse = RetrofitClient.getPairingApiService(context, serverUrl).pairDevice(
                    PairingRequest(
                        key = pairingKey,
                        deviceType = "android",
                        deviceId = deviceId,
                        clientPublicKey = clientKey.publicKeySpkiB64
                    )
                )
                val pairBody = pairResponse.body()
                if (!pairResponse.isSuccessful || pairBody == null) {
                    _pairingState.value = PairingState.Error(
                        context.getString(R.string.pairing_failed)
                    )
                    return@launch
                }

                val wrappedKey = pairBody.wrappedKey
                val serverPublicKey = pairBody.serverPublicKey
                val nonce = pairBody.nonce
                if (wrappedKey.isNullOrEmpty() || serverPublicKey.isNullOrEmpty() || nonce.isNullOrEmpty()) {
                    _pairingState.value = PairingState.Error(
                        context.getString(R.string.pairing_failed) + ": 配对响应缺少密钥材料"
                    )
                    return@launch
                }

                val deviceKey = EcdhKeyWrap.unwrapDeviceKey(
                    clientPrivateKey = clientKey.privateKey,
                    clientPublicSpki = clientKey.publicKeySpki,
                    serverPublicKeyB64 = serverPublicKey,
                    wrappedKeyB64 = wrappedKey,
                    nonceB64 = nonce,
                    deviceId = deviceId,
                    pairingKey = pairingKey
                )

                if (!KeyStorage.saveKey(context, deviceKey, serverUrl)) {
                    _pairingState.value = PairingState.Error(
                        context.getString(R.string.pairing_failed) + ": 本机安全存储不可用"
                    )
                    return@launch
                }

                com.todoapp.data.crypto.CryptoInterceptor.getInstance(context.applicationContext).refreshKey()
                RetrofitClient.clearToken(context.applicationContext)
                RetrofitClient.setBaseUrl(serverUrl)
                AppConfig.setBaseUrl(context.applicationContext, serverUrl)

                pairBody.tailnet?.let { cfg ->
                    val wrappedCfg = cfg.wrappedConfig
                    val cfgServerPub = cfg.serverPublicKey
                    val cfgNonce = cfg.nonce
                    if (wrappedCfg.isNullOrEmpty() || cfgServerPub.isNullOrEmpty() || cfgNonce.isNullOrEmpty()) {
                        _pairingState.value = PairingState.Error(
                            context.getString(R.string.pairing_failed) + ": 内网配置缺少加密材料"
                        )
                        return@launch
                    }
                    val controlUrl: String
                    val authKey: String
                    try {
                        val cfgJson = org.json.JSONObject(
                            EcdhKeyWrap.unwrapPairingConfig(
                                clientPrivateKey = clientKey.privateKey,
                                clientPublicSpki = clientKey.publicKeySpki,
                                serverPublicKeyB64 = cfgServerPub,
                                wrappedConfigB64 = wrappedCfg,
                                nonceB64 = cfgNonce,
                                deviceId = deviceId,
                                pairingKey = pairingKey
                            )
                        )
                        controlUrl = cfgJson.optString("control_url", "")
                        authKey = cfgJson.optString("auth_key", "")
                    } catch (e: Exception) {
                        _pairingState.value = PairingState.Error(
                            context.getString(R.string.pairing_failed) + ": 内网配置解密失败，请联系管理员释放密钥后重发"
                        )
                        return@launch
                    }
                    if (controlUrl.isNotBlank() && authKey.isNotBlank()) {
                        val appCtx = context.applicationContext
                        val existing = TailnetSettings(appCtx)
                        val wasEnabled = existing.isEnabled
                        val saved = TailnetManager.saveConfig(
                            appCtx,
                            existing.hostname.ifBlank { TailnetSettings.defaultHostname() },
                            authKey,
                            controlUrl,
                            existing.acceptRoutes
                        )
                        if (!saved) {
                            _pairingState.value = PairingState.Error(
                                context.getString(R.string.pairing_failed) +
                                    ": 配对成功但内网密钥无法安全保存，请联系管理员释放密钥后重发"
                            )
                            return@launch
                        }
                        if (!wasEnabled) {
                            TailnetManager.setEnabled(appCtx, true)
                            RetrofitClient.rebuild()
                            NotificationSocketController.restart(appCtx)
                        }
                    }
                }

                _pairingState.value = PairingState.Success(
                    context.getString(R.string.pairing_success)
                )

            } catch (e: Exception) {
                _pairingState.value = PairingState.Error(
                    context.getString(R.string.pairing_failed) + ": ${e.message}"
                )
            }
        }
    }

    private fun resolveDeviceId(context: android.content.Context): String {
        val prefs = context.getSharedPreferences("TodoAppPrefs", android.content.Context.MODE_PRIVATE)
        val existing = prefs.getString("device_id", null)
        if (!existing.isNullOrEmpty()) {
            return existing
        }
        val id = Settings.Secure.getString(
            context.contentResolver,
            Settings.Secure.ANDROID_ID
        ) ?: return ""
        prefs.edit().putString("device_id", id).apply()
        return id
    }
}
