package com.todoapp.ui.tasks

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.todoapp.R
import com.todoapp.data.local.Task
import com.todoapp.data.local.TaskDao
import com.todoapp.data.repository.TaskRepository
import com.todoapp.utils.DateTimeUtils
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import java.util.UUID
import javax.inject.Inject

sealed class TaskDetailState {
    object Idle : TaskDetailState()
    object Loading : TaskDetailState()
    data class Success(val task: Task) : TaskDetailState()
    data class Error(val message: String) : TaskDetailState()
}

data class TaskFormState(
    val titleError: String? = null,
    val descriptionError: String? = null,
    val isFormValid: Boolean = false
)

@HiltViewModel
class TaskDetailViewModel @Inject constructor(
    private val taskDao: TaskDao,
    private val taskRepository: TaskRepository
) : ViewModel() {

    private val _uiState = MutableStateFlow<TaskDetailState>(TaskDetailState.Idle)
    val uiState: StateFlow<TaskDetailState> = _uiState.asStateFlow()

    private val _formState = MutableStateFlow(TaskFormState())
    val formState: StateFlow<TaskFormState> = _formState.asStateFlow()

    private var originalTask: Task? = null
    var hasUnsavedChanges: Boolean = false
        private set

    private var currentTitle: String = ""
    private var currentDescription: String = ""
    private var currentDueDate: String = ""
    private var currentStatus: String = "todo"
    private var currentPriority: String = "medium"
    private var currentRecurrenceType: String = ""
    private var currentCategoryId: Long = 0

    /** 当前身份的分类缓存（驱动编辑弹层的分类 chip；游客态含预置三分类） */
    private val _categoryOptions = MutableStateFlow<List<com.todoapp.data.local.Category>>(emptyList())
    val categoryOptions: StateFlow<List<com.todoapp.data.local.Category>> = _categoryOptions.asStateFlow()

    fun loadCategories() {
        viewModelScope.launch {
            _categoryOptions.value = taskRepository.getCategoriesForCurrent()
        }
    }

    fun updateCategoryId(id: Long) {
        currentCategoryId = id
        checkUnsavedChanges()
    }

    fun loadTask(taskId: String, context: android.content.Context) {
        viewModelScope.launch {
            _uiState.value = TaskDetailState.Loading

            taskRepository.getTaskByLocalId(taskId)
                .onSuccess { task ->
                    originalTask = task.copy()
                    currentTitle = task.title
                    currentDescription = task.description
                    currentDueDate = task.dueAt?.substringBefore("T")?.takeIf { it.isNotBlank() } ?: ""
                    currentStatus = task.status
                    currentPriority = task.priority
                    currentRecurrenceType = task.recurrenceType
                    currentCategoryId = task.categoryId
                    hasUnsavedChanges = false
                    validateForm(currentTitle, currentDescription, currentDueDate, context)
                    loadCategories()
                    _uiState.value = TaskDetailState.Success(task)
                }
                .onError { e ->
                    val errorMessage = when {
                        e is NoSuchElementException -> context.getString(R.string.task_not_found)
                        else -> context.getString(R.string.task_load_failed, e.message)
                    }
                    _uiState.value = TaskDetailState.Error(errorMessage)
                }
        }
    }

    fun validateTitle(title: String, context: android.content.Context) {
        currentTitle = title
        val error = when {
            title.isBlank() -> context.getString(R.string.task_title_empty)
            title.length > 200 -> context.getString(R.string.task_title_too_long)
            else -> null
        }
        val currentFormState = _formState.value
        val isFormValid = error == null && currentFormState.descriptionError == null
        _formState.value = currentFormState.copy(titleError = error, isFormValid = isFormValid)
        checkUnsavedChanges()
    }

    fun validateDescription(description: String, context: android.content.Context) {
        currentDescription = description
        val error = when {
            description.length > 2000 -> context.getString(R.string.task_description_too_long)
            else -> null
        }
        val currentFormState = _formState.value
        val isFormValid = currentFormState.titleError == null && error == null
        _formState.value = currentFormState.copy(descriptionError = error, isFormValid = isFormValid)
        checkUnsavedChanges()
    }

    fun validateDueDate(date: String) {
        currentDueDate = date
        checkUnsavedChanges()
    }

    fun updateStatus(status: String) {
        currentStatus = status
        checkUnsavedChanges()
    }

    fun updatePriority(priority: String) {
        currentPriority = priority
        checkUnsavedChanges()
    }

    fun updateRecurrence(rule: String) {
        currentRecurrenceType = rule
        checkUnsavedChanges()
    }

    fun validateForm(title: String, description: String, dueDate: String, context: android.content.Context) {
        validateTitle(title, context)
        validateDescription(description, context)
        validateDueDate(dueDate)
    }

    private fun checkUnsavedChanges() {
        hasUnsavedChanges = originalTask?.let { task ->
            currentTitle != task.title ||
            currentDescription != task.description ||
            currentDueDate != task.dueAt?.substringBefore("T")?.takeIf { it.isNotBlank() } ?: "" ||
            currentStatus != task.status ||
            currentPriority != task.priority ||
            currentRecurrenceType != task.recurrenceType ||
            currentCategoryId != task.categoryId
        } ?: false
    }

    fun updateTask(context: android.content.Context) {
        viewModelScope.launch {
            // 先取当前任务再切 Loading：getCurrentTask 仅在 Success 状态返回任务，
            // 若先置 Loading 会导致任务永远取不到、更新静默失效
            val task = getCurrentTask() ?: return@launch

            _uiState.value = TaskDetailState.Loading

            if (!_formState.value.isFormValid) {
                _uiState.value = TaskDetailState.Error(context.getString(R.string.task_fix_form_errors))
                return@launch
            }

            val updated = task.copy(
                title = currentTitle,
                description = currentDescription,
                status = currentStatus,
                priority = currentPriority,
                // 输入框为空表示用户清除了截止日期，应置 null 而不是保留旧值
                dueAt = if (currentDueDate.isNotBlank()) "${currentDueDate}T00:00:00Z" else null,
                categoryId = currentCategoryId,
                updatedAt = DateTimeUtils.getCurrentTimestamp(),
                // 本地行保留"上次同步回写的服务端版本"作为 delta 基线 CV（乐观锁契约，
                // 见 TaskRepository.addToDeltaQueue 注释）；预递增 +1 会使 CV 与 oldVer 失配
                // 触发虚假冲突，且无服务端确认时基线累计漂移
                serverVersion = task.serverVersion,
                lastModified = DateTimeUtils.getCurrentTimestamp(),
                recurrenceType = currentRecurrenceType,
                // 首次设置循环时生成系列 ID；清除循环时保留旧值（规则为空即不参与循环）
                recurrenceSeriesId = when {
                    currentRecurrenceType.isBlank() -> task.recurrenceSeriesId
                    task.recurrenceSeriesId.isBlank() -> UUID.randomUUID().toString()
                    else -> task.recurrenceSeriesId
                }
            )

            taskRepository.updateTask(updated)
                .onSuccess {
                    originalTask = updated.copy()
                    hasUnsavedChanges = false
                    _uiState.value = TaskDetailState.Success(updated)
                }
                .onError { e ->
                    _uiState.value = TaskDetailState.Error(
                        context.getString(R.string.task_update_failed, e.message)
                    )
                }
        }
    }

    fun deleteTask(context: android.content.Context) {
        viewModelScope.launch {
            // 与 updateTask 同理：先取任务再切 Loading
            val task = getCurrentTask() ?: return@launch

            _uiState.value = TaskDetailState.Loading

            taskRepository.deleteTask(task)
                .onSuccess {
                    _uiState.value = TaskDetailState.Success(task)
                }
                .onError { e ->
                    _uiState.value = TaskDetailState.Error(
                        context.getString(R.string.task_delete_failed, e.message)
                    )
                }
        }
    }

    fun revertChanges() {
        originalTask?.let { task ->
            currentTitle = task.title
            currentDescription = task.description
            currentDueDate = task.dueAt?.substringBefore("T")?.takeIf { it.isNotBlank() } ?: ""
            currentStatus = task.status
            currentPriority = task.priority
            currentRecurrenceType = task.recurrenceType
            currentCategoryId = task.categoryId
            hasUnsavedChanges = false
            _formState.value = TaskFormState(titleError = null, descriptionError = null, isFormValid = true)
        }
    }

    fun getCurrentFormValues(): Map<String, String> {
        return mapOf(
            "title" to currentTitle,
            "description" to currentDescription,
            "due_date" to currentDueDate,
            "status" to currentStatus,
            "priority" to currentPriority,
            "recurrence_type" to currentRecurrenceType,
            "category_id" to currentCategoryId.toString()
        )
    }

    fun getCurrentTask(): Task? {
        val state = _uiState.value
        if (state is TaskDetailState.Success) {
            return state.task
        }
        return null
    }
}
