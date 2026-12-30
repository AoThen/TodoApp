package com.todoapp.ui.settings

import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.Toast
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.view.isVisible
import androidx.fragment.app.Fragment
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import androidx.navigation.NavOptions
import androidx.navigation.fragment.findNavController
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.todoapp.BuildConfig
import com.todoapp.R
import com.todoapp.config.AppConfig
import com.todoapp.data.backup.ImportExportManager
import com.todoapp.data.notify.NotificationSocketController
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.remote.ServerSwitchHelper
import com.todoapp.data.repository.AuthRepository
import com.todoapp.data.repository.TaskRepository
import com.todoapp.data.tailnet.TailnetCertPin
import com.todoapp.data.tailnet.TailnetHttp
import com.todoapp.data.tailnet.TailnetManager
import com.todoapp.data.tailnet.TailnetSettings
import com.todoapp.databinding.FragmentSettingsBinding
import com.todoapp.utils.ServerUrlValidator
import com.todoapp.utils.ThemeUtils
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.IOException
import javax.inject.Inject

@AndroidEntryPoint
class SettingsFragment : Fragment() {

    private var _binding: FragmentSettingsBinding? = null
    private val binding get() = _binding!!

    @Inject lateinit var authRepository: AuthRepository
    @Inject lateinit var taskRepository: TaskRepository

    private val importExportManager = ImportExportManager()

    private enum class ExportFormat { JSON, CSV }

    private val exportJsonLauncher = registerForActivityResult(
        ActivityResultContracts.CreateDocument("application/json")
    ) { uri -> if (uri != null) writeExport(uri, ExportFormat.JSON) }

    private val exportCsvLauncher = registerForActivityResult(
        ActivityResultContracts.CreateDocument("text/csv")
    ) { uri -> if (uri != null) writeExport(uri, ExportFormat.CSV) }

    private val importJsonLauncher = registerForActivityResult(
        ActivityResultContracts.OpenDocument()
    ) { uri -> if (uri != null) importFrom(uri) }

    // 部分文件管理器会把 .json 标为 text/plain 或 application/octet-stream，一并放行，
    // 内容合法性由解析层校验兜底
    private val importMimeTypes = arrayOf(
        "application/json", "text/plain", "application/octet-stream"
    )

    /** Tailnet 配置（EncryptedSP 构造昂贵，页面生命周期内只建一次） */
    private var tailnetSettings: TailnetSettings? = null

    /** 程序化改开关时压制监听器，避免 renderTailnetState 触发 setEnabled 二次副作用 */
    private var suppressTailnetSwitchCallback = false

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?
    ): View {
        _binding = FragmentSettingsBinding.inflate(inflater, container, false)
        return binding.root
    }

    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)

        setupDarkModeToggle()
        setupInfoRows()
        setupTailnetSection()
        setupDataActions()
        setupLogout()
    }

    private fun setupDarkModeToggle() {
        // 开关展示当前生效的外观（未设置过时反映系统深色状态）
        val systemDark = (resources.configuration.uiMode and
            android.content.res.Configuration.UI_MODE_NIGHT_MASK) ==
            android.content.res.Configuration.UI_MODE_NIGHT_YES
        binding.switchDarkMode.isChecked = when {
            ThemeUtils.isDarkModeSet(requireContext()) -> ThemeUtils.isDarkMode(requireContext())
            else -> systemDark
        }
        binding.switchDarkMode.setOnCheckedChangeListener { _, checked ->
            ThemeUtils.setDarkMode(requireContext(), checked)
        }
    }

    private fun setupInfoRows() {
        // 服务器地址（只读展示，来自构建配置或本地覆盖）
        binding.tvServerUrl.text = AppConfig.getBaseUrl()

        // 修改服务器地址（切换后需重新登录并配对）
        binding.btnEditServerUrl.setOnClickListener {
            showEditServerUrlDialog()
        }

        // 应用版本号
        binding.tvVersion.text = BuildConfig.VERSION_NAME

        // 重新配对设备
        binding.btnRePair.setOnClickListener {
            findNavController().navigate(R.id.action_settingsFragment_to_pairingFragment)
        }
    }

    // ---------- Tailnet 内网直连 ----------

    private fun setupTailnetSection() {
        val ctx = requireContext()
        val s = tailnetSettings ?: TailnetSettings(ctx).also { tailnetSettings = it }
        binding.switchTailnet.isChecked = s.isEnabled
        binding.switchTailnet.setOnCheckedChangeListener { _, checked ->
            if (suppressTailnetSwitchCallback) return@setOnCheckedChangeListener
            TailnetManager.setEnabled(ctx, checked)
            // 网络层代理/证书信任在 client 构建时定型，切换后必须重建
            rebuildNetworkLayer()
        }
        binding.btnTailnetConfig.setOnClickListener { showTailnetConfigDialog() }
        binding.btnTailnetDisconnect.setOnClickListener {
            suppressTailnetSwitchCallback = true
            binding.switchTailnet.isChecked = false
            suppressTailnetSwitchCallback = false
            TailnetManager.setEnabled(ctx, false)
            rebuildNetworkLayer()
        }
        binding.btnTailnetRetry.setOnClickListener {
            TailnetManager.start()
        }
        binding.btnTailnetOpenLink.setOnClickListener {
            openUrl(binding.tvTailnetLoginUrl.text.toString())
        }
        binding.btnTailnetProbeCert.setOnClickListener { probeServerCert() }
        binding.btnTailnetDnsProbe.setOnClickListener { TailnetManager.diagnoseServerDns() }

        viewLifecycleOwner.lifecycleScope.launch {
            repeatOnLifecycle(Lifecycle.State.RESUMED) {
                TailnetManager.status.collect { renderTailnetState(it) }
            }
        }
    }

    private fun renderTailnetState(state: TailnetManager.TailnetUiState) {
        if (_binding == null || !isAdded) return
        val s = tailnetSettings ?: TailnetSettings(requireContext()).also { tailnetSettings = it }
        suppressTailnetSwitchCallback = true
        binding.switchTailnet.isChecked = s.isEnabled
        suppressTailnetSwitchCallback = false

        binding.tvTailnetStatus.text = when (state.status) {
            "starting" -> getString(R.string.settings_tailnet_status_starting)
            "running" -> getString(R.string.settings_tailnet_status_connected)
            "recovering" -> getString(R.string.settings_tailnet_status_recovering)
            "error" -> getString(R.string.settings_tailnet_status_error)
            "closed" -> getString(R.string.settings_tailnet_status_closed)
            else -> getString(R.string.settings_tailnet_status_unconfigured)
        }

        if (state.status == "running" && state.targetMode.isNotEmpty()) {
            binding.tvTailnetMode.isVisible = true
            binding.tvTailnetMode.text = when {
                state.targetMode == "direct" ->
                    getString(R.string.settings_tailnet_mode_direct)
                state.targetMode.startsWith("relay:") ->
                    getString(
                        R.string.settings_tailnet_mode_relay_region,
                        state.targetMode.removePrefix("relay:")
                    )
                else -> getString(R.string.settings_tailnet_mode_relay)
            }
        } else {
            binding.tvTailnetMode.isVisible = false
        }

        val details = buildList {
            if (state.selfIp.isNotEmpty()) add("Tailnet IP ${state.selfIp}")
            if (state.subnetRoutes.isNotEmpty()) {
                add("共享子网 ${state.subnetRoutes.joinToString(", ")}")
            }
        }
        binding.tvTailnetDetail.isVisible = details.isNotEmpty()
        if (details.isNotEmpty()) {
            binding.tvTailnetDetail.text = details.joinToString(" · ")
        }

        val pendingVisible = state.status == "starting" && state.loginUrl.isNotEmpty()
        binding.layoutTailnetPending.isVisible = pendingVisible
        if (pendingVisible) {
            binding.tvTailnetLoginUrl.text = state.loginUrl
        }

        binding.tvTailnetError.isVisible = state.status == "error" && state.lastError.isNotEmpty()
        if (binding.tvTailnetError.isVisible) {
            binding.tvTailnetError.text = state.lastError
        }

        val dns = state.dnsDiagnostic
        binding.tvTailnetDnsResult.isVisible = dns != null
        if (dns != null) {
            binding.tvTailnetDnsResult.text = when {
                dns.error.isNotEmpty() -> dns.error
                dns.ips.isEmpty() -> getString(R.string.settings_tailnet_dns_no_address, dns.host)
                else -> {
                    val resolvers = if (dns.resolvers.isEmpty()) "" else
                        " · " + getString(R.string.settings_tailnet_dns_resolver, dns.resolvers.joinToString(", "))
                    getString(R.string.settings_tailnet_dns_resolved, dns.host, dns.ips.joinToString(", ")) + resolvers
                }
            }
        }

        binding.btnTailnetRetry.isVisible = state.status == "error"
        binding.btnTailnetDisconnect.isVisible =
            state.status == "running" || state.status == "recovering" || state.status == "starting"

        renderTailnetCertRow()
    }

    /** 证书指纹确认状态（按当前服务器地址的 host:port 维度展示） */
    private fun renderTailnetCertRow() {
        val warning = TailnetHttp.certPinFailure
        binding.tvTailnetCertWarning.isVisible = warning != null
        if (warning != null) {
            binding.tvTailnetCertWarning.text = getString(R.string.settings_tailnet_cert_pin_failed, warning)
        }
        val (host, port) = currentServerHostPort()
        val baseUrl = AppConfig.getBaseUrl()
        if (host.isEmpty()) {
            binding.tvTailnetCert.setText(R.string.settings_tailnet_cert_title)
            binding.btnTailnetProbeCert.isEnabled = false
            return
        }
        if (baseUrl.startsWith("http://")) {
            binding.tvTailnetCert.setText(R.string.settings_tailnet_cert_http)
            binding.btnTailnetProbeCert.isEnabled = false
            return
        }
        val pinned = tailnetSettings?.isCertPinned("$host:$port") == true
        binding.tvTailnetCert.text = if (pinned) {
            getString(R.string.settings_tailnet_cert_pinned)
        } else {
            getString(R.string.settings_tailnet_cert_unpinned)
        }
        binding.btnTailnetProbeCert.isEnabled = true
    }

    private fun showTailnetConfigDialog() {
        val ctx = requireContext()
        val s = tailnetSettings ?: TailnetSettings(ctx).also { tailnetSettings = it }
        val view = LayoutInflater.from(ctx).inflate(R.layout.dialog_tailnet_config, null)
        val editHostname = view.findViewById<com.google.android.material.textfield.TextInputEditText>(
            R.id.editTailnetHostname
        )
        val editAuthKey = view.findViewById<com.google.android.material.textfield.TextInputEditText>(
            R.id.editTailnetAuthKey
        )
        val editControl = view.findViewById<com.google.android.material.textfield.TextInputEditText>(
            R.id.editTailnetControlUrl
        )
        val chkRoutes = view.findViewById<com.google.android.material.checkbox.MaterialCheckBox>(
            R.id.chkTailnetRoutes
        )
        editHostname.setText(s.hostname.ifEmpty { TailnetSettings.defaultHostname() })
        editAuthKey.setText(s.authKey)
        editControl.setText(s.controlUrl)
        chkRoutes.isChecked = s.acceptRoutes

        MaterialAlertDialogBuilder(ctx)
            .setTitle(R.string.settings_tailnet_btn_config)
            .setView(view)
            .setPositiveButton(R.string.ok) { _, _ ->
                val hostname = editHostname.text?.toString()?.trim()?.takeIf { it.isNotEmpty() }
                    ?: TailnetSettings.defaultHostname()
                val authKey = editAuthKey.text?.toString()?.trim().orEmpty()
                val controlUrl = editControl.text?.toString()?.trim().orEmpty()
                val saved = TailnetManager.saveConfig(ctx, hostname, authKey, controlUrl, chkRoutes.isChecked)
                if (!saved) {
                    Toast.makeText(ctx, R.string.settings_tailnet_authkey_save_failed, Toast.LENGTH_LONG).show()
                    return@setPositiveButton
                }
                Toast.makeText(ctx, R.string.settings_tailnet_saved, Toast.LENGTH_SHORT).show()
                rebuildNetworkLayer()
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    /** 探测当前服务器证书指纹并引导 TOFU 确认（换证书需重新确认）；探测失败时允许手动输入指纹 */
    private fun probeServerCert() {
        val (host, port) = currentServerHostPort()
        if (host.isEmpty()) return
        viewLifecycleOwner.lifecycleScope.launch {
            val fingerprint = withContext(Dispatchers.IO) {
                TailnetCertPin.probeFingerprint(host, port)
            }
            if (_binding == null || !isAdded) return@launch
            if (fingerprint == null) {
                showManualCertDialog(host, port)
                return@launch
            }
            showCertConfirmDialog(host, port, fingerprint)
        }
    }

    private fun showCertConfirmDialog(host: String, port: Int, fingerprint: String) {
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.settings_tailnet_cert_confirm_title)
            .setMessage(
                getString(R.string.settings_tailnet_cert_confirm_message, host, port, fingerprint)
            )
            .setPositiveButton(R.string.settings_tailnet_btn_trust) { _, _ ->
                saveCertPin(host, port, fingerprint)
            }
            .setNegativeButton(android.R.string.cancel, null)
            .setNeutralButton(R.string.settings_tailnet_btn_manual) { _, _ ->
                showManualCertDialog(host, port)
            }
            .show()
    }

    private fun showManualCertDialog(host: String, port: Int) {
        val ctx = requireContext()
        val view = LayoutInflater.from(ctx)
            .inflate(R.layout.dialog_tailnet_manual_cert, null)
        val editText = view.findViewById<com.google.android.material.textfield.TextInputEditText>(
            R.id.editTailnetManualFingerprint
        )
        MaterialAlertDialogBuilder(ctx)
            .setTitle(R.string.settings_tailnet_cert_manual_title)
            .setView(view)
            .setPositiveButton(R.string.settings_tailnet_btn_trust) { _, _ ->
                val raw = editText.text?.toString().orEmpty()
                val fp = raw.uppercase().replace(":", "").replace(" ", "")
                if (fp.length != 64 || !fp.all { it in '0'..'9' || it in 'A'..'F' }) {
                    Toast.makeText(ctx, R.string.settings_tailnet_cert_invalid, Toast.LENGTH_LONG).show()
                    return@setPositiveButton
                }
                saveCertPin(host, port, fp)
            }
            .setNegativeButton(android.R.string.cancel, null)
            .show()
    }

    private fun saveCertPin(host: String, port: Int, fingerprint: String) {
        val saved = (tailnetSettings ?: TailnetSettings(requireContext()).also { tailnetSettings = it })
            .setCertPin("$host:$port", fingerprint)
        if (saved) {
            rebuildNetworkLayer()
            renderTailnetCertRow()
        } else {
            Toast.makeText(
                requireContext(),
                R.string.settings_tailnet_cert_save_failed,
                Toast.LENGTH_LONG
            ).show()
        }
    }

    /** 当前服务器地址的 host/port（证书探测与 pin 查找共用） */
    private fun currentServerHostPort(): Pair<String, Int> {
        val baseUrl = AppConfig.getBaseUrl()
        return try {
            val uri = java.net.URI(baseUrl)
            val host = uri.host ?: return "" to 0
            val port = when {
                uri.port > 0 -> uri.port
                baseUrl.startsWith("https") -> 443
                else -> 80
            }
            host to port
        } catch (e: Exception) {
            "" to 0
        }
    }

    /** Tailnet/证书状态变化后重建网络栈与通知长连接 */
    private fun rebuildNetworkLayer() {
        RetrofitClient.rebuild()
        NotificationSocketController.restart(requireContext())
    }

    private fun openUrl(url: String) {
        if (url.isBlank()) return
        val ctx = context ?: return
        try {
            startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
        } catch (e: Exception) {
            Toast.makeText(ctx, url, Toast.LENGTH_LONG).show()
        }
    }

    private fun showEditServerUrlDialog() {
        val view = LayoutInflater.from(requireContext())
            .inflate(R.layout.dialog_edit_server_url, null)
        val editText = view.findViewById<com.google.android.material.textfield.TextInputEditText>(
            R.id.editServerUrl
        )
        editText.setText(AppConfig.getBaseUrl())

        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.settings_edit_server_url)
            .setView(view)
            .setPositiveButton(R.string.ok) { _, _ ->
                val url = editText.text.toString().trim()
                if (!ServerUrlValidator.isValidServerUrl(url)) {
                    Toast.makeText(requireContext(), R.string.settings_server_url_invalid, Toast.LENGTH_LONG).show()
                    return@setPositiveButton
                }
                val normalized = ServerUrlValidator.normalizeBaseUrl(url)
                if (normalized == AppConfig.getBaseUrl()) return@setPositiveButton
                if (ServerUrlValidator.requiresPlainHttpWarning(url)) {
                    showPlainHttpWarningDialog(normalized)
                } else {
                    showConfirmServerChangeDialog(normalized)
                }
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    /** 公网 http 强警告（不阻断）：确认后进入既有切换确认流程 */
    private fun showPlainHttpWarningDialog(normalized: String) {
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.plain_http_warning_title)
            .setMessage(R.string.plain_http_warning_message)
            .setPositiveButton(R.string.ok) { _, _ -> showConfirmServerChangeDialog(normalized) }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    private fun showConfirmServerChangeDialog(newUrl: String) {
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.settings_server_url_confirm_title)
            .setMessage(R.string.settings_server_url_confirm_message)
            .setPositiveButton(R.string.ok) { _, _ -> performServerUrlChange(newUrl) }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    /**
     * 切换服务器 = 重置会话：旧服务器的登录凭据、设备配对密钥与待同步修改全部作废，
     * 防止旧账号数据以新账号身份上传到新服务器造成串写。
     * 游客态没有登录凭据，保留其待同步队列，登录后仍可合并上传。
     */
    private fun performServerUrlChange(newUrl: String) {
        val appContext = requireContext().applicationContext
        viewLifecycleOwner.lifecycleScope.launch {
            withContext(Dispatchers.IO) {
                // 切换服务器 = 重置会话：已登录需清空待同步队列，游客态保留队列待登录后合并
                ServerSwitchHelper.resetSession(
                    appContext,
                    clearPendingDeltas = authRepository.isLoggedIn()
                )
                AppConfig.setBaseUrl(appContext, newUrl)
                RetrofitClient.setBaseUrl(newUrl)
            }
            NotificationSocketController.stop()
            // suspend 恢复时视图可能已被销毁（用户切走 tab/返回）：守卫后再触达 binding/requireContext
            if (_binding == null || !isAdded) return@launch
            Toast.makeText(requireContext(), R.string.settings_server_url_changed, Toast.LENGTH_LONG).show()
            if (AppConfig.isGuestMode(appContext)) {
                // 游客态无会话可重置：原地刷新展示地址即可
                binding.tvServerUrl.text = AppConfig.getBaseUrl()
            } else {
                // 已配对信息随切换作废，回到配对入口重新走"登录 + 配对"流程
                findNavController().navigate(
                    R.id.pairingFragment,
                    null,
                    NavOptions.Builder().setPopUpTo(0, true).build()
                )
            }
        }
    }

    private fun setupDataActions() {
        binding.btnExportJson.setOnClickListener {
            exportJsonLauncher.launch(ImportExportManager.exportFileName("json"))
        }
        binding.btnExportCsv.setOnClickListener {
            exportCsvLauncher.launch(ImportExportManager.exportFileName("csv"))
        }
        binding.btnImportJson.setOnClickListener {
            importJsonLauncher.launch(importMimeTypes)
        }
    }

    private fun setupLogout() {
        // 游客/未登录态提供登录入口；已登录则展示退出登录
        binding.btnLogin.isVisible = !authRepository.isLoggedIn()
        binding.btnLogin.setOnClickListener {
            findNavController().navigate(R.id.loginFragment)
        }

        // 防御：任何路径下未登录都不展示退出登录入口
        binding.btnLogout.isVisible = authRepository.isLoggedIn()
        binding.btnLogout.setOnClickListener {
            MaterialAlertDialogBuilder(requireContext())
                .setTitle(R.string.settings_logout_confirm_title)
                .setMessage(R.string.settings_logout_confirm_message)
                .setPositiveButton(R.string.settings_logout) { _, _ -> performLogout() }
                .setNegativeButton(android.R.string.cancel, null)
                .show()
        }
    }

    private fun performLogout() {
        viewLifecycleOwner.lifecycleScope.launch {
            // 离线或服务端登出失败时也会清除本地会话
            authRepository.logout()
            // 清空待同步队列：防止旧账号的离线修改以新账号身份上传，造成跨账号串写
            taskRepository.clearDeltaQueue()
            NotificationSocketController.stop()
            // 离线时登出等待超时可达 30s：恢复时视图多半已被销毁，守卫后再触达 UI/导航
            if (_binding == null || !isAdded) return@launch
            Toast.makeText(requireContext(), R.string.settings_logout_done, Toast.LENGTH_SHORT).show()
            findNavController().navigate(
                R.id.loginFragment,
                null,
                NavOptions.Builder().setPopUpTo(0, true).build()
            )
        }
    }

    private fun writeExport(uri: Uri, format: ExportFormat) {
        viewLifecycleOwner.lifecycleScope.launch {
            val result = withContext(Dispatchers.IO) {
                try {
                    val tasks = taskRepository.getAllTasks().first()
                    val content = when (format) {
                        ExportFormat.JSON -> importExportManager.toJson(tasks)
                        ExportFormat.CSV -> importExportManager.toCsv(tasks)
                    }
                    requireContext().contentResolver.openOutputStream(uri)?.use { stream ->
                        stream.write(content.toByteArray(Charsets.UTF_8))
                        stream.flush()
                    } ?: throw IOException("output stream unavailable")
                    Result.success(tasks.size)
                } catch (e: kotlinx.coroutines.CancellationException) {
                    throw e
                } catch (e: Exception) {
                    Result.failure<Int>(e)
                }
            }
            result.onSuccess { count ->
                Toast.makeText(
                    requireContext(),
                    getString(R.string.settings_export_success, count),
                    Toast.LENGTH_SHORT
                ).show()
            }.onFailure {
                Toast.makeText(requireContext(), R.string.settings_export_failed, Toast.LENGTH_SHORT).show()
            }
        }
    }

    private fun importFrom(uri: Uri) {
        viewLifecycleOwner.lifecycleScope.launch {
            val result = withContext(Dispatchers.IO) {
                try {
                    val json = requireContext().contentResolver.openInputStream(uri)?.use { stream ->
                        stream.readBytes().toString(Charsets.UTF_8)
                    } ?: throw IOException("input stream unavailable")
                    val parsed = importExportManager.parseImport(json)
                    var imported = 0
                    for (item in parsed.valid) {
                        // 复用离线创建链路：写入本地库并入 delta 队列，联网后自动同步
                        val created = taskRepository.createTask(
                            title = item.title.orEmpty().trim(),
                            description = item.description.orEmpty(),
                            status = item.status ?: "todo",
                            priority = item.priority ?: "medium",
                            dueAt = item.dueAt?.takeIf { it.isNotBlank() }
                        )
                        if (created.isSuccess) {
                            imported++
                        }
                    }
                    Result.success(imported to parsed.invalid)
                } catch (e: kotlinx.coroutines.CancellationException) {
                    throw e
                } catch (e: Exception) {
                    Result.failure<Pair<Int, Int>>(e)
                }
            }
            result.onSuccess { (imported, skipped) ->
                val message = if (skipped > 0) {
                    getString(R.string.settings_import_partial, imported, skipped)
                } else {
                    getString(R.string.settings_import_success, imported)
                }
                Toast.makeText(requireContext(), message, Toast.LENGTH_SHORT).show()
            }.onFailure {
                Toast.makeText(requireContext(), R.string.settings_import_failed, Toast.LENGTH_SHORT).show()
            }
        }
    }

    override fun onDestroyView() {
        super.onDestroyView()
        _binding = null
    }
}
