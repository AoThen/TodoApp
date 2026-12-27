package com.todoapp.ui.tasks

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import com.todoapp.data.local.Category
import com.todoapp.data.remote.CategoryResponse
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.repository.TaskRepository
import com.todoapp.utils.Result
import io.mockk.coEvery
import io.mockk.every
import io.mockk.mockk
import io.mockk.mockkObject
import io.mockk.unmockkAll
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.setMain
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class CategoryManageViewModelTest {

    private lateinit var viewModel: CategoryManageViewModel
    private lateinit var taskRepository: TaskRepository
    private lateinit var mockApi: com.todoapp.data.remote.ApiService
    private val context: Context = ApplicationProvider.getApplicationContext()

    private val cats = listOf(
        Category(id = 1, userId = "user-1", name = "工作", color = "#3b82f6", sortOrder = 0.0),
        Category(id = 2, userId = "user-1", name = "生活", color = "#10b981", sortOrder = 1.0)
    )

    @Before
    fun setup() {
        Dispatchers.setMain(UnconfinedTestDispatcher())
        taskRepository = mockk()
        mockkObject(RetrofitClient)
        mockApi = mockk()
        every { RetrofitClient.getApiService(any()) } returns mockApi
        every { RetrofitClient.getAccessToken(any()) } returns "x.y.z"
        coEvery { taskRepository.getCategoriesForCurrent() } returns cats
        coEvery { taskRepository.currentUserId() } returns "user-1"
        coEvery { taskRepository.getCategories(any()) } returns cats
        coEvery { taskRepository.refreshLocalCategories(any(), any()) } returns Unit
        coEvery { taskRepository.zeroTaskCategoryId(any(), any()) } returns Unit
        viewModel = CategoryManageViewModel(taskRepository, context)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
        unmockkAll()
    }

    private fun stubList(
        cats: List<CategoryResponse> = emptyList(),
        ok: Boolean = true
    ) {
        if (ok) {
            coEvery { mockApi.getCategories() } returns retrofit2.Response.success(cats)
        } else {
            coEvery { mockApi.getCategories() } throws java.io.IOException("offline")
        }
    }

    @Test
    fun `load 拉取当前身份分类缓存`() {
        val loaded = runBlocking { viewModel.load() }
        assertEquals(cats, loaded)
        assertEquals(cats, viewModel.categories.value)
    }

    @Test
    fun `add 成功后刷新本地分类缓存`() {
        stubList(
            listOf(
                CategoryResponse(1, "工作", "#3b82f6", 0.0),
                CategoryResponse(2, "生活", "#10b981", 1.0),
                CategoryResponse(3, "健身", "#f59e0b", 2.0)
            )
        )
        coEvery { mockApi.createCategory(any()) } returns retrofit2.Response.success(CategoryResponse(3, "健身", "#f59e0b", 2.0))
        val updatedCats = cats + Category(3, "user-1", "健身", "#f59e0b", 2.0)
        coEvery { taskRepository.getCategories(any()) } returns updatedCats

        val result = runBlocking { viewModel.add("健身") }

        assertTrue(result is Result.Success<*>)
        assertEquals(3, viewModel.categories.value.size)
        assertEquals("健身", viewModel.categories.value[2].name)
        assertFalse(viewModel.busy.value)
        io.mockk.coVerify(exactly = 0) { taskRepository.zeroTaskCategoryId(any(), any()) }
    }

    @Test
    fun `rename 成功后刷新本地分类缓存`() {
        stubList(
            listOf(
                CategoryResponse(1, "项目", "#3b82f6", 0.0),
                CategoryResponse(2, "生活", "#10b981", 1.0)
            )
        )
        coEvery { mockApi.renameCategory(any(), any()) } returns
            retrofit2.Response.success(CategoryResponse(1, "项目", "#3b82f6", 0.0))
        coEvery { taskRepository.getCategories(any()) } returns
            cats.map { if (it.id == 1L) it.copy(name = "项目") else it }

        val result = runBlocking { viewModel.rename(1, "项目") }

        assertTrue(result is Result.Success<*>)
        assertEquals("项目", viewModel.categories.value[0].name)
    }

    @Test
    fun `delete 成功后归零其下任务并刷新分类缓存`() {
        val remaining = listOf(CategoryResponse(2, "生活", "#10b981", 1.0))
        stubList(remaining)
        coEvery { mockApi.deleteCategory(any()) } returns
            retrofit2.Response.success(com.todoapp.data.remote.DeleteCategoryResponse("ok", 4))
        coEvery { taskRepository.getCategories(any()) } returns
            listOf(cats[1])

        val result = runBlocking { viewModel.delete(1) }

        assertTrue(result is Result.Success<*>)
        assertEquals(1, viewModel.categories.value.size)
        assertEquals(2L, viewModel.categories.value[0].id)
        io.mockk.coVerify { taskRepository.zeroTaskCategoryId("user-1", 1) }
    }

    @Test
    fun `delete 失败时不清零任务`() {
        stubList(emptyList())
        coEvery { mockApi.deleteCategory(any()) } returns
            retrofit2.Response.error(409, ResponseBody.create("application/json".toMediaType(), "{}"))
        coEvery { taskRepository.getCategories(any()) } returns cats

        val result = runBlocking { viewModel.delete(1) }

        assertTrue(result is Result.Error)
        io.mockk.coVerify(exactly = 0) { taskRepository.zeroTaskCategoryId(any(), any()) }
    }

    @Test
    fun `add 空名称校验失败不发请求`() {
        val result = runBlocking { viewModel.add("   ") }
        assertTrue(result is Result.Error)
        io.mockk.coVerify(exactly = 0) { mockApi.createCategory(any()) }
        assertFalse(viewModel.busy.value)
    }
}
