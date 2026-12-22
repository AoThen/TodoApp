package com.todoapp.ui.pairing

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.Toast
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.content.ContextCompat
import androidx.fragment.app.Fragment
import androidx.fragment.app.viewModels
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import androidx.navigation.NavOptions
import androidx.navigation.fragment.findNavController
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.todoapp.R
import com.todoapp.TodoApp
import com.todoapp.config.AppConfig
import com.todoapp.data.notify.NotificationSocketController
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.remote.ServerSwitchHelper
import com.todoapp.databinding.FragmentPairingBinding
import com.todoapp.ui.QRScannerActivity
import com.todoapp.utils.ServerUrlValidator
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONObject

@AndroidEntryPoint
class PairingFragment : Fragment() {

    private var _binding: FragmentPairingBinding? = null
    private val binding get() = _binding!!
    
    private val viewModel: PairingViewModel by viewModels()
    
    private val cameraPermissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { isGranted ->
        if (isGranted) {
            startQRScanner()
        } else {
            showCameraPermissionDialog()
        }
    }

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?
    ): View {
        _binding = FragmentPairingBinding.inflate(inflater, container, false)
        return binding.root
    }

    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)
        
        setupClickListeners()
        setupObservers()
    }

    private fun setupClickListeners() {
        binding.btnScanQR.setOnClickListener {
            ensureLoggedInThen { checkCameraPermissionAndScan() }
        }
        
        binding.btnManualPair.setOnClickListener {
            ensureLoggedInThen { showManualPairDialog() }
        }

        binding.btnCustomServer.setOnClickListener {
            showCustomServerDialog()
        }

        binding.btnGuestMode.setOnClickListener { enterGuestMode() }
    }

    /**
     * 游客模式：跳过登录直接离线使用，任务先落在本地，之后登录会自动并入账号并同步
     */
    private fun enterGuestMode() {
        AppConfig.setGuestMode(requireContext(), true)
        Toast.makeText(requireContext(), R.string.guest_mode_entered, Toast.LENGTH_SHORT).show()
        findNavController().navigate(
            R.id.taskListFragment,
            null,
            NavOptions.Builder().setPopUpTo(0, true).build()
        )
    }

    /**
     * 设备配对接口需要登录态（服务端鉴权路由），未登录时先引导登录
     */
    private fun ensureLoggedInThen(action: () -> Unit) {
        val app = requireActivity().application as TodoApp
        if (app.isUserLoggedIn()) {
            action()
        } else {
            Toast.makeText(requireContext(), R.string.pairing_login_required_message, Toast.LENGTH_LONG).show()
            // 走 action（popUpTo 配对页 inclusive）：清掉配对页再进登录页，
            // 避免返回键在 配对页↔登录页 之间往返
            findNavController().navigate(R.id.action_pairingFragment_to_loginFragment)
        }
    }

    private fun setupObservers() {
        viewLifecycleOwner.lifecycleScope.launch {
            // repeatOnLifecycle：离开 STARTED 后停止收集，避免 detach 后仍触发
            // requireContext()/binding 相关逻辑造成崩溃窗口
            viewLifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
                viewModel.pairingState.collect { state ->
                    when (state) {
                        is PairingState.Idle -> {
                            binding.progressBar.visibility = View.GONE
                            binding.btnScanQR.isEnabled = true
                            binding.btnManualPair.isEnabled = true
                            binding.btnCustomServer.isEnabled = true
                            binding.btnGuestMode.isEnabled = true
                        }
                        is PairingState.Loading -> {
                            binding.progressBar.visibility = View.VISIBLE
                            binding.btnScanQR.isEnabled = false
                            binding.btnManualPair.isEnabled = false
                            binding.btnCustomServer.isEnabled = false
                            binding.btnGuestMode.isEnabled = false
                        }
                        is PairingState.Success -> {
                            binding.progressBar.visibility = View.GONE
                            Toast.makeText(requireContext(), R.string.pairing_success, Toast.LENGTH_SHORT).show()
                            // 配对成功后接通通知实时通道（未登录时内部会安全跳过）
                            com.todoapp.data.notify.NotificationSocketController.start(requireContext())
                            val app = requireActivity().application as TodoApp
                            if (app.isUserLoggedIn()) {
                                // 已登录：清栈进入主界面（与登录/游客入口语义一致）
                                findNavController().navigate(
                                    R.id.taskListFragment,
                                    null,
                                    NavOptions.Builder().setPopUpTo(0, true).build()
                                )
                            } else {
                                navigateToLogin()
                            }
                        }
                        is PairingState.Error -> {
                            binding.progressBar.visibility = View.GONE
                            binding.btnScanQR.isEnabled = true
                            binding.btnManualPair.isEnabled = true
                            binding.btnCustomServer.isEnabled = true
                            binding.btnGuestMode.isEnabled = true
                            Toast.makeText(requireContext(), state.message, Toast.LENGTH_LONG).show()
                        }
                    }
                }
            }
        }
    }

    private fun checkCameraPermissionAndScan() {
        when {
            ContextCompat.checkSelfPermission(
                requireContext(),
                Manifest.permission.CAMERA
            ) == PackageManager.PERMISSION_GRANTED -> {
                startQRScanner()
            }
            shouldShowRequestPermissionRationale(Manifest.permission.CAMERA) -> {
                showCameraPermissionDialog()
            }
            else -> {
                cameraPermissionLauncher.launch(Manifest.permission.CAMERA)
            }
        }
    }

    private fun startQRScanner() {
        val intent = Intent(requireContext(), QRScannerActivity::class.java)
        qrScannerLauncher.launch(intent)
    }

    private val qrScannerLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) { result ->
        // 扫码页以自定义 RESULT_SUCCESS(1001) 表示配对码获取成功
        if (result.resultCode == QRScannerActivity.RESULT_SUCCESS) {
            val qrData = result.data?.getStringExtra(QRScannerActivity.EXTRA_QR_RESULT)
            if (!qrData.isNullOrEmpty()) {
                viewModel.pairDevice(qrData, requireContext())
            } else {
                Toast.makeText(requireContext(), R.string.pairing_invalid_qr, Toast.LENGTH_SHORT).show()
            }
        }
    }

    private fun showCameraPermissionDialog() {
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.pairing_camera_permission_required)
            .setMessage(getString(R.string.pairing_camera_permission_required))
            .setPositiveButton(R.string.ok) { _, _ ->
                cameraPermissionLauncher.launch(Manifest.permission.CAMERA)
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    private fun showManualPairDialog() {
        val view = LayoutInflater.from(requireContext()).inflate(R.layout.dialog_manual_pair, null)
        val editText = view.findViewById<com.google.android.material.textfield.TextInputEditText>(R.id.editPairingCode)
        
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.pairing_manual_pair)
            .setView(view)
            .setPositiveButton(R.string.ok) { _, _ ->
                val pairingCode = editText.text.toString().trim()
                if (pairingCode.isNotEmpty()) {
                    viewModel.pairDevice(pairingCode, requireContext())
                } else {
                    Toast.makeText(requireContext(), R.string.pairing_invalid_qr, Toast.LENGTH_SHORT).show()
                }
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    private fun showCustomServerDialog() {
        val view = LayoutInflater.from(requireContext()).inflate(R.layout.dialog_custom_server, null)
        val editText = view.findViewById<com.google.android.material.textfield.TextInputEditText>(
            R.id.editCustomServerUrl
        )
        // 预填当前地址（去掉接口前缀，便于直接编辑主机部分）
        editText.setText(AppConfig.getBaseUrl().removeSuffix("/api/v1/"))

        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.pairing_custom_server)
            .setView(view)
            .setPositiveButton(R.string.ok) { _, _ ->
                val url = editText.text.toString().trim()
                if (!ServerUrlValidator.isValidServerUrl(url)) {
                    Toast.makeText(requireContext(), R.string.pairing_invalid_server, Toast.LENGTH_LONG).show()
                    return@setPositiveButton
                }
                if (ServerUrlValidator.requiresPlainHttpWarning(url)) {
                    // 公网 http 强警告（不阻断）：用户确认后继续
                    MaterialAlertDialogBuilder(requireContext())
                        .setTitle(R.string.plain_http_warning_title)
                        .setMessage(R.string.plain_http_warning_message)
                        .setPositiveButton(R.string.ok) { _, _ -> applyCustomServer(url) }
                        .setNegativeButton(R.string.cancel, null)
                        .show()
                } else {
                    applyCustomServer(url)
                }
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    /**
     * 自定义服务器：先持久化地址（登录/同步通道随之指向新服务端），
     * 已登录则直接复用 pairDevice 完成配对（无配对凭据时由服务端 initPairing 下发通道密钥），
     * 未登录则引导先登录，登录后回到本页再次点击即可完成配对。
     */
    private fun applyCustomServer(url: String) {
        val appContext = requireContext().applicationContext
        val app = requireActivity().application as TodoApp
        // 与当前生效地址比较：确实切换服务器时才重置会话（同地址重新配对不受影响）
        val switchingServer = RetrofitClient.getBaseUrl() != ServerUrlValidator.normalizeBaseUrl(url)

        viewLifecycleOwner.lifecycleScope.launch {
            if (switchingServer) {
                // 切换服务器 = 重置会话：清除旧服务器的登录凭据/配对密钥/待同步修改（游客态保留队列）
                withContext(Dispatchers.IO) {
                    ServerSwitchHelper.resetSession(appContext, clearPendingDeltas = app.isUserLoggedIn())
                }
                AppConfig.setBaseUrl(appContext, url)
                RetrofitClient.setBaseUrl(url)
                NotificationSocketController.stop()
            }

            if (app.isUserLoggedIn()) {
                // 复用 pairDevice：无配对凭据时由服务端 initPairing 下发通道密钥
                val pairingJson = JSONObject(
                    mapOf(
                        "type" to "todoapp-pairing",
                        "v" to 2,
                        "server" to url
                    )
                ).toString()
                viewModel.pairDevice(pairingJson, requireContext())
            } else {
                Toast.makeText(requireContext(), R.string.pairing_login_required_message, Toast.LENGTH_LONG).show()
                findNavController().navigate(R.id.action_pairingFragment_to_loginFragment)
            }
        }
    }

    private fun navigateToLogin() {
        findNavController().navigate(R.id.action_pairingFragment_to_loginFragment)
    }

    override fun onDestroyView() {
        super.onDestroyView()
        _binding = null
    }
}