package com.todoapp.ui

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import com.todoapp.R
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.xmlpull.v1.XmlPullParser

/**
 * 导航图配置防回归：缺 app:destination 的 <action> 膨胀后 destinationId 默认为 0，
 * navigate() 时退化为"只弹栈不导航"的空操作（历史缺陷：登录成功后弹空回退栈白屏）。
 * 直接解析 XML 资源断言每个 action 都声明了目的地，不依赖 navigation 库内部 API。
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NavigationGraphTest {

    @Test
    fun everyActionDeclaresDestination() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        val parser = context.resources.getXml(R.navigation.nav_graph)

        var actionCount = 0
        var type = parser.next()
        while (type != XmlPullParser.END_DOCUMENT) {
            if (type == XmlPullParser.START_TAG && parser.name == "action") {
                actionCount++
                val destination = parser.getAttributeValue(APP_NAMESPACE, "destination")
                val destResId = destination?.toIntOrNull()
                assertTrue(
                    "action ${parser.getAttributeValue(ANDROID_NAMESPACE, "id")} 缺 app:destination" +
                        "（缺省时 destinationId=0，运行时会退化为只弹栈的无效导航）",
                    destResId != null && destResId != 0
                )
            }
            type = parser.next()
        }
        assertTrue("nav_graph 未包含任何 action（XML 结构变更可能导致本测试失效）", actionCount > 0)
    }

    private companion object {
        const val ANDROID_NAMESPACE = "http://schemas.android.com/apk/res/android"
        const val APP_NAMESPACE = "http://schemas.android.com/apk/res-auto"
    }
}
