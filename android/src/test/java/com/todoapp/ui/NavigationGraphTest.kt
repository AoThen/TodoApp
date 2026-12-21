package com.todoapp.ui

import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

/**
 * 导航图配置防回归：缺 app:destination 的 <action> 膨胀后 destinationId 默认为 0，
 * navigate() 时退化为“只弹栈不导航”的空操作（历史缺陷：登录成功后弹空回退栈白屏）。
 * 直接解析 nav_graph.xml 源码断言每个 action 都声明了存在的目的地（纯 JUnit，不依赖 Robolectric 资源）。
 */
class NavigationGraphTest {

    @Test
    fun everyActionDeclaresExistingDestination() {
        val graphFile = findGraphFile()
        val doc = DocumentBuilderFactory.newInstance()
            .apply { isNamespaceAware = true }
            .newDocumentBuilder()
            .parse(graphFile)

        val ids = Regex("@\\+?id/(\\w+)")
        val declaredIds = ids.findAll(graphFile.readText())
            .map { it.groupValues[1] }
            .toSet()

        val actions = doc.getElementsByTagName("action")
        assertTrue("nav_graph 未包含任何 action（XML 结构变更可能导致本测试失效）", actions.length > 0)

        for (i in 0 until actions.length) {
            val action = actions.item(i) as org.w3c.dom.Element
            val actionId = action.getAttributeNS(ANDROID_NAMESPACE, "id").ifBlank { "#$i" }
            val destination = action.getAttributeNS(APP_NAMESPACE, "destination")
            assertTrue(
                "action $actionId 缺 app:destination（缺省时 destinationId=0，运行时会退化为只弹栈的无效导航）",
                destination.isNotBlank()
            )
            val destName = ids.find(destination)?.groupValues?.get(1)
            assertTrue(
                "action $actionId 的 app:destination=$destination 指向不存在的 id",
                destName != null && destName in declaredIds
            )
        }
    }

    private fun findGraphFile(): File {
        val candidates = listOf(
            File("src/main/res/navigation/nav_graph.xml"),
            File("android/src/main/res/navigation/nav_graph.xml"),
        )
        return candidates.firstOrNull { it.isFile }
            ?: error("未找到 nav_graph.xml（工作目录 ${File(".").absolutePath}）")
    }

    private companion object {
        const val ANDROID_NAMESPACE = "http://schemas.android.com/apk/res/android"
        const val APP_NAMESPACE = "http://schemas.android.com/apk/res-auto"
    }
}
