package com.todoapp.ui.auth

import android.app.Dialog
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import androidx.appcompat.app.AlertDialog
import androidx.fragment.app.DialogFragment
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import com.todoapp.R
import com.todoapp.databinding.DialogChangepasswordBinding
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.launch
import androidx.lifecycle.lifecycleScope

/**
 * 强制改密对话框：管理员建号/重置密码后置位 must_change_password，
 * 登录成功时以不可取消对话框拦截；改密成功后由 LoginViewModel 重发
 * Success（mustChangePassword=false）交回登录观察逻辑完成导航，本框自行关闭。
 *
 * 经父 Fragment（LoginFragment）共享同一 LoginViewModel 实例；
 * 错误经 changePasswordState 内联展示，对话框不关闭。
 */
@AndroidEntryPoint
class ChangePasswordDialogFragment : DialogFragment() {

    private var _binding: DialogChangepasswordBinding? = null
    private val binding get() = _binding!!

    private val viewModel: LoginViewModel
        get() = (requireParentFragment() as LoginFragment).loginViewModel

    override fun onCreateDialog(savedInstanceState: Bundle?): Dialog {
        return AlertDialog.Builder(requireContext())
            .setTitle(R.string.change_password_title)
            .setCancelable(false)
            .create()
    }

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?
    ): View {
        _binding = DialogChangepasswordBinding.inflate(inflater, container, false)
        return binding.root
    }

    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)
        isCancelable = false
        observeState()
        binding.buttonChangepasswordSubmit.setOnClickListener { submit() }
    }

    private fun observeState() {
        val owner: LifecycleOwner = viewLifecycleOwner
        owner.lifecycleScope
            .launch {
                owner.repeatOnLifecycle(Lifecycle.State.STARTED) {
                    viewModel.changePasswordState.collect { state ->
                        binding.changePasswordError.visibility =
                            if (state.error != null) View.VISIBLE else View.GONE
                        binding.changePasswordError.text = state.error
                        val submitting = state.submitting
                        binding.buttonChangepasswordSubmit.isEnabled = !submitting
                        binding.buttonChangepasswordSubmit.setText(
                            if (submitting) R.string.change_password_submitting
                            else R.string.change_password_submit
                        )
                    }
                }
            }
        owner.lifecycleScope
            .launch {
                owner.repeatOnLifecycle(Lifecycle.State.STARTED) {
                    viewModel.loginState.collect { state ->
                        // 改密成功（VM 重发 Success 且标记清零）→ 关闭对话框，导航由登录观察逻辑完成
                        if (state is LoginState.Success && !state.mustChangePassword) {
                            dismissAllowingStateLoss()
                        }
                    }
                }
            }
    }

    private fun submit() {
        val oldPassword = binding.editChangepasswordCurrent.text.toString()
        val newPassword = binding.editChangepasswordNew.text.toString()
        val confirmPassword = binding.editChangepasswordConfirm.text.toString()
        if (oldPassword.isBlank() || newPassword.isBlank()) {
            return
        }
        if (newPassword != confirmPassword) {
            binding.changePasswordError.visibility = View.VISIBLE
            binding.changePasswordError.setText(R.string.change_password_mismatch)
            return
        }
        binding.changePasswordError.visibility = View.GONE
        viewModel.changePassword(oldPassword, newPassword)
    }

    override fun onDestroyView() {
        super.onDestroyView()
        _binding = null
    }
}
