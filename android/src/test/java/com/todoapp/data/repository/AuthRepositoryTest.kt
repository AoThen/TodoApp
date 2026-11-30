package com.todoapp.data.repository

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import com.todoapp.data.remote.ApiService
import com.todoapp.data.remote.LoginResponse
import com.todoapp.data.remote.RefreshResponse
import com.todoapp.data.remote.RetrofitClient
import io.mockk.coEvery
import io.mockk.every
import io.mockk.mockk
import io.mockk.mockkObject
import io.mockk.unmockkAll
import io.mockk.verify
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import retrofit2.Response

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AuthRepositoryTest {

    private lateinit var repo: AuthRepository
    private lateinit var mockApi: ApiService
    private val context: Context = ApplicationProvider.getApplicationContext()

    private fun jwt(payloadJson: String): String {
        val payload = java.util.Base64.getUrlEncoder().encodeToString(payloadJson.toByteArray())
        return "header.$payload.signature"
    }

    private fun validJwt(): String = jwt(
        """{"user_id":"42","token_type":"access","exp":${System.currentTimeMillis() / 1000 + 3600}}"""
    )

    private fun expiredJwt(): String = jwt(
        """{"user_id":"42","token_type":"access","exp":${System.currentTimeMillis() / 1000 - 100}}"""
    )

    private fun refreshJwt(): String = jwt(
        """{"user_id":"42","token_type":"refresh","exp":${System.currentTimeMillis() / 1000 + 3600}}"""
    )

    @Before
    fun setUp() {
        mockkObject(RetrofitClient)
        mockApi = mockk()
        every { RetrofitClient.getApiService(any()) } returns mockApi
        repo = AuthRepository(context)
    }

    @After
    fun tearDown() {
        unmockkAll()
    }

    @Test
    fun isLoggedIn_noToken_false() {
        every { RetrofitClient.getAccessToken(any()) } returns ""
        assertFalse(repo.isLoggedIn())
    }

    @Test
    fun isLoggedIn_validToken_true() {
        every { RetrofitClient.getAccessToken(any()) } returns validJwt()
        assertTrue(repo.isLoggedIn())
    }

    @Test
    fun isLoggedIn_expiredToken_true() {
        // 过期令牌交 401 自动续期链路，视为已登录
        every { RetrofitClient.getAccessToken(any()) } returns expiredJwt()
        assertTrue(repo.isLoggedIn())
    }

    @Test
    fun isLoggedIn_refreshToken_false() {
        every { RetrofitClient.getAccessToken(any()) } returns refreshJwt()
        assertFalse(repo.isLoggedIn())
    }

    @Test
    fun isLoggedIn_malformedToken_false() {
        every { RetrofitClient.getAccessToken(any()) } returns "not-a-jwt"
        assertFalse(repo.isLoggedIn())
    }

    @Test
    fun login_success_savesTokens() = runBlocking {
        val body = LoginResponse(accessToken = "acc", refreshToken = "ref", expiresIn = 3600)
        coEvery { mockApi.login(any()) } returns Response.success(body)

        val result = repo.login("a@b.com", "pwd")

        assertTrue(result.isSuccess)
        assertEquals("acc", result.getOrThrow().accessToken)
        verify(exactly = 1) { RetrofitClient.saveAccessToken(any(), "acc") }
        verify(exactly = 1) { RetrofitClient.saveRefreshToken(any(), "ref") }
    }

    @Test
    fun login_serverError_fails() = runBlocking {
        coEvery { mockApi.login(any()) } returns Response.error(
            401, """{"error":"未授权"}""".toResponseBody("application/json".toMediaType())
        )

        val result = repo.login("a@b.com", "pwd")

        assertTrue(result.isFailure)
    }

    @Test
    fun refreshToken_success_savesAccessToken() = runBlocking {
        val body = RefreshResponse(accessToken = "new-acc", expiresIn = 3600)
        coEvery { mockApi.refreshToken() } returns Response.success(body)

        val result = repo.refreshToken()

        assertTrue(result.isSuccess)
        assertEquals("new-acc", result.getOrThrow().accessToken)
        verify(exactly = 1) { RetrofitClient.saveAccessToken(any(), "new-acc") }
    }

    @Test
    fun refreshToken_serverError_fails() = runBlocking {
        coEvery { mockApi.refreshToken() } returns Response.error(
            401, """{"error":"未授权"}""".toResponseBody("application/json".toMediaType())
        )

        val result = repo.refreshToken()

        assertTrue(result.isFailure)
    }
}
