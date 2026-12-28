package com.todoapp.ui.tasks

import android.app.Dialog
import android.graphics.Color
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.InputMethodManager
import androidx.fragment.app.viewModels
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import androidx.recyclerview.widget.LinearLayoutManager
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.bottomsheet.BottomSheetDialogFragment
import com.todoapp.R
import com.todoapp.databinding.BottomSheetCategoryManageBinding
import com.todoapp.databinding.ItemCategoryBinding
import com.todoapp.data.local.Category
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.launch

/**
 * 分类管理底部弹层：新增 / 更名（行内输入）/ 删除（确认对话框明示任务归零）。
 * 仅在线可用（游客模式无此入口）；成功后即时刷新本地缓存与任务归属。
 */
@AndroidEntryPoint
class CategoryManageBottomSheet : BottomSheetDialogFragment() {

    private var _binding: BottomSheetCategoryManageBinding? = null
    private val binding get() = _binding!!

    private val viewModel: CategoryManageViewModel by viewModels()

    private val adapter = CategoryAdapter(
        onRename = { category, target ->
            // viewLifecycleOwner：回调经 binding 访问，弹层 dismiss（onDestroyView 置空 _binding）后
            // Fragment 级 scope 仍存活的请求返回会 NPE；view 销毁即取消
            viewLifecycleOwner.lifecycleScope.launch {
                val result = viewModel.rename(category.id, target)
                if (result is com.todoapp.utils.Result.Error) {
                    showError(result.exception.message ?: getString(R.string.category_rename_error))
                } else {
                    hideError()
                }
            }
        },
        onDelete = { category ->
            showDeleteConfirm(category)
        }
    )

    override fun onCreateDialog(savedInstanceState: Bundle?): Dialog {
        val dialog = super.onCreateDialog(savedInstanceState) as BottomSheetDialog
        dialog.setOnShowListener {
            dialog.behavior?.state = BottomSheetBehavior.STATE_EXPANDED
        }
        return dialog
    }

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?
    ): View {
        _binding = BottomSheetCategoryManageBinding.inflate(inflater, container, false)
        return binding.root
    }

    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)
        binding.recyclerCategories.layoutManager = LinearLayoutManager(requireContext())
        binding.recyclerCategories.adapter = adapter

        binding.btnCategoryAdd.setOnClickListener {
            val name = binding.etCategoryName.text?.toString().orEmpty()
            if (name.isBlank()) return@setOnClickListener
            val imm = requireContext().getSystemService(android.content.Context.INPUT_METHOD_SERVICE) as InputMethodManager
            imm.hideSoftInputFromWindow(binding.etCategoryName.windowToken, 0)
            binding.etCategoryName.setText("")
            viewLifecycleOwner.lifecycleScope.launch {
                val result = viewModel.add(name)
                if (result is com.todoapp.utils.Result.Error) {
                    showError(result.exception.message ?: getString(R.string.category_add_error))
                } else {
                    hideError()
                }
            }
        }

        viewLifecycleOwner.lifecycleScope.launch {
            viewLifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
                launch {
                    viewModel.load()
                }
                viewModel.categories.collect { cats ->
                    adapter.submitList(cats)
                }
            }
        }
    }

    private fun showDeleteConfirm(category: Category) {
        androidx.appcompat.app.AlertDialog.Builder(requireContext())
            .setTitle(getString(R.string.category_delete_title, category.name))
            .setMessage(R.string.category_delete_confirm_message)
            .setPositiveButton(R.string.category_delete) { _, _ ->
                viewLifecycleOwner.lifecycleScope.launch {
                    val result = viewModel.delete(category.id)
                    if (result is com.todoapp.utils.Result.Error) {
                        showError(result.exception.message ?: getString(R.string.category_delete_error))
                    }
                }
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    private fun showError(message: String) {
        binding.tvCategoryError.text = message
        binding.tvCategoryError.visibility = View.VISIBLE
    }

    private fun hideError() {
        binding.tvCategoryError.visibility = View.GONE
    }

    override fun onDestroyView() {
        super.onDestroyView()
        _binding = null
    }

    companion object {
        const val TAG = "CategoryManageBottomSheet"
    }

    private class CategoryAdapter(
        private val onRename: (Category, String) -> Unit,
        private val onDelete: (Category) -> Unit
    ) : androidx.recyclerview.widget.RecyclerView.Adapter<CategoryAdapter.CategoryHolder>() {

        private var items: List<Category> = emptyList()

        fun submitList(list: List<Category>) {
            items = list
            notifyDataSetChanged()
        }

        override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): CategoryHolder {
            return CategoryHolder(ItemCategoryBinding.inflate(LayoutInflater.from(parent.context), parent, false))
        }

        override fun getItemCount(): Int = items.size

        override fun onBindViewHolder(holder: CategoryHolder, position: Int) {
            holder.bind(items[position], onRename, onDelete)
        }

        class CategoryHolder(private val binding: ItemCategoryBinding) :
            androidx.recyclerview.widget.RecyclerView.ViewHolder(binding.root) {

            private var current: Category? = null
            private var editing = false

            fun bind(category: Category, onRename: (Category, String) -> Unit, onDelete: (Category) -> Unit) {
                current = category
                editing = false
                binding.root.visibility = View.VISIBLE
                binding.ivCategoryDot.backgroundTintList =
                    android.content.res.ColorStateList.valueOf(
                        try {
                            Color.parseColor(category.color)
                        } catch (_: Exception) {
                            0xFF6366F1.toInt()
                        }
                    )
                binding.tvCategoryName.text = category.name
                binding.tvCategoryName.visibility = View.VISIBLE
                binding.etName.visibility = View.GONE
                binding.btnConfirmRename.visibility = View.GONE
                binding.btnCategoryRename.visibility = View.VISIBLE
                binding.btnCategoryDelete.visibility = View.VISIBLE
                // 任务数：本地缓存无法得知每个分类的任务数（列表在 ViewModel 侧过滤），仅显示分类名
                binding.tvCategoryCount.visibility = View.GONE

                binding.btnCategoryRename.setOnClickListener {
                    editing = true
                    binding.tvCategoryName.visibility = View.GONE
                    binding.tvCategoryCount.visibility = View.GONE
                    binding.btnCategoryRename.visibility = View.GONE
                    binding.btnCategoryDelete.visibility = View.GONE
                    binding.etName.visibility = View.VISIBLE
                    binding.btnConfirmRename.visibility = View.VISIBLE
                    binding.etName.setText(category.name)
                    binding.etName.requestFocus()
                    binding.etName.setSelection(binding.etName.text?.length ?: 0)
                }
                binding.btnConfirmRename.setOnClickListener {
                    val target = binding.etName.text?.toString().orEmpty()
                    onRename(category, target)
                    editing = false
                }
                binding.btnCategoryDelete.setOnClickListener { onDelete(category) }
            }
        }
    }
}
