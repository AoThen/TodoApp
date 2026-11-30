package com.todoapp.data.notify

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import com.todoapp.data.local.AppDatabase
import com.todoapp.data.local.Notification as NotificationEntity
import com.todoapp.utils.DateTimeUtils
import io.mockk.every
import io.mockk.mockkObject
import io.mockk.unmockkAll
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NotificationManagerTest {

    private lateinit var testDb: AppDatabase
    private lateinit var manager: NotificationManager
    private val context: Context = ApplicationProvider.getApplicationContext()
    private val userId = 42

    @Before
    fun setUp() {
        testDb = AppDatabase.getInMemoryInstance(context)
        mockkObject(AppDatabase.Companion)
        // NotificationManager 构造时通过 AppDatabase.getInstance 取库：拦截为内存库
        every { AppDatabase.getInstance(any()) } returns testDb
        manager = NotificationManager(context, userId)
    }

    @After
    fun tearDown() {
        testDb.close()
        unmockkAll()
    }

    private fun seedNotification(
        type: String = "task",
        title: String = "标题",
        content: String = "内容",
        isRead: Boolean = false,
        expiresAt: String? = null
    ): Long = runBlocking {
        testDb.notificationDao().insertNotification(
            NotificationEntity(
                userId = userId,
                type = type,
                title = title,
                content = content,
                priority = "normal",
                isRead = isRead,
                createdAt = DateTimeUtils.getCurrentTimestamp(),
                expiresAt = expiresAt
            )
        )
    }

    @Test
    fun createNotification_persists() = runBlocking {
        val id = manager.createNotification("task", "标题", "内容")

        assertTrue(id > 0)
        val list = testDb.notificationDao().getNotificationsPaginated(userId, 10, 0)
        assertEquals(1, list.size)
        assertEquals("标题", list[0].title)
        assertEquals("task", list[0].type)
    }

    @Test
    fun getNotifications_paginated() = runBlocking {
        seedNotification(title = "一")
        seedNotification(title = "二")

        val page1 = manager.getNotifications(1, 10)
        assertEquals(2, page1.size)

        val page2 = manager.getNotifications(2, 10)
        assertEquals(0, page2.size)
    }

    @Test
    fun getUnreadCount_all() = runBlocking {
        seedNotification(isRead = false)
        seedNotification(isRead = false)
        seedNotification(isRead = true)

        assertEquals(2, manager.getUnreadCount())
    }

    @Test
    fun getUnreadCount_byType() = runBlocking {
        seedNotification(type = "task", isRead = false)
        seedNotification(type = "system", isRead = false)

        assertEquals(1, manager.getUnreadCount(listOf("task")))
    }

    @Test
    fun markAsRead_existing() = runBlocking {
        val id = seedNotification(isRead = false)

        assertTrue(manager.markAsRead(id))

        val notification = testDb.notificationDao().getNotificationById(id)
        assertTrue(notification!!.isRead)
    }

    @Test
    fun markAsRead_missing_returnsFalse() = runBlocking {
        assertFalse(manager.markAsRead(99999L))
    }

    @Test
    fun markAllAsRead_clearsAll() = runBlocking {
        seedNotification(isRead = false)
        seedNotification(isRead = false)

        val count = manager.markAllAsRead()

        assertEquals(2, count)
        assertEquals(0, manager.getUnreadCount())
    }

    @Test
    fun deleteNotification_removes() = runBlocking {
        val id = seedNotification()

        assertTrue(manager.deleteNotification(id))

        assertNull(testDb.notificationDao().getNotificationById(id))
    }

    @Test
    fun clearNotifications_removesAll() = runBlocking {
        seedNotification()
        seedNotification()

        val count = manager.clearNotifications()

        assertEquals(2, count)
        assertEquals(0, manager.getNotifications(1, 10).size)
    }

    @Test
    fun clearNotifications_withOlderThanDays() = runBlocking {
        seedNotification()
        seedNotification()

        // olderThanDays <= 0 视为清空全部
        val count = manager.clearNotifications(0)

        assertEquals(2, count)
        assertEquals(0, manager.getNotifications(1, 10).size)
    }
}
