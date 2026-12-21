package com.todoapp.ui.conflicts

import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.Toast
import androidx.fragment.app.Fragment
import androidx.fragment.app.viewModels
import androidx.lifecycle.lifecycleScope
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import com.todoapp.R
import com.todoapp.data.local.Conflict
import com.todoapp.databinding.FragmentConflictsBinding
import com.todoapp.databinding.ItemConflictBinding
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.launch

/**
 * 冲突解决页：列出 DeltaSyncWorker 落库的冲突，提供"保留本地 / 使用服务器"两种裁决。
 * 由任务列表顶部横幅进入（有未解决冲突时才显示）。
 */
@AndroidEntryPoint
class ConflictsFragment : Fragment() {

    private var _binding: FragmentConflictsBinding? = null
    private val binding get() = _binding!!
    private val viewModel: ConflictListViewModel by viewModels()
    private lateinit var adapter: ConflictAdapter

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?
    ): View {
        _binding = FragmentConflictsBinding.inflate(inflater, container, false)
        return binding.root
    }

    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)

        adapter = ConflictAdapter()
        binding.recyclerViewConflicts.apply {
            layoutManager = LinearLayoutManager(requireContext())
            adapter = this@ConflictsFragment.adapter
        }

        refresh()
    }

    private fun refresh() {
        // resolve 回调来自 viewModelScope（长于视图生命周期）：视图已销毁时直接跳过
        if (_binding == null) return
        viewLifecycleOwner.lifecycleScope.launch {
            viewModel.loadConflicts().let { conflicts ->
                adapter.submit(conflicts)
                binding.tvConflictsEmpty.visibility =
                    if (conflicts.isEmpty()) View.VISIBLE else View.GONE
            }
        }
    }

    private fun afterResolve() {
        refresh()
    }

    private inner class ConflictAdapter : RecyclerView.Adapter<ConflictAdapter.VH>() {
        private var items: List<Conflict> = emptyList()

        fun submit(list: List<Conflict>) {
            items = list
            notifyDataSetChanged()
        }

        inner class VH(val b: ItemConflictBinding) : RecyclerView.ViewHolder(b.root)

        override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): VH {
            return VH(ItemConflictBinding.inflate(LayoutInflater.from(parent.context), parent, false))
        }

        override fun onBindViewHolder(holder: VH, position: Int) {
            val conflict = items[position]
            holder.b.tvConflictReason.text = getString(R.string.conflict_reason_prefix) + reasonLabel(conflict.reason)
            holder.b.tvConflictServerId.text = getString(R.string.conflict_local_id_prefix) + conflict.localId
            holder.b.btnKeepLocal.setOnClickListener {
                viewModel.resolveKeepLocal(conflict) {
                    afterResolve()
                    toast(getString(R.string.conflict_kept_local))
                }
            }
            holder.b.btnUseServer.setOnClickListener {
                viewModel.resolveUseServer(conflict,
                    onDone = {
                        afterResolve()
                        toast(getString(R.string.conflict_used_server))
                    },
                    onError = { msg ->
                        afterResolve()
                        toast(msg)
                    }
                )
            }
        }

        override fun getItemCount(): Int = items.size
    }

    private fun reasonLabel(reason: String): String = when (reason) {
        "intelligent_merge" -> getString(R.string.conflict_reason_merge)
        "delete_while_modified" -> getString(R.string.conflict_reason_delete)
        else -> reason
    }

    private fun toast(msg: String) {
        // 异步回调触发时 Fragment 可能已 detach：context 为空则放弃提示
        val ctx = context ?: return
        Toast.makeText(ctx, msg, Toast.LENGTH_SHORT).show()
    }

    override fun onDestroyView() {
        super.onDestroyView()
        _binding = null
    }
}
