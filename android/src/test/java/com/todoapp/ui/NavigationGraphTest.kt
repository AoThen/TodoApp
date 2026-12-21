package com.todoapp.ui

import android.app.Application
import androidx.collection.SparseArrayCompat
import androidx.navigation.NavAction
import androidx.navigation.NavDestination
import androidx.navigation.NavGraph
import androidx.navigation.NavInflater
import androidx.test.core.app.ApplicationProvider
import com.todoapp.R
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/**
 * 导航图配置防回归：缺 app:destination 的 action 膨胀后 destinationId 默认为 0，
 * navigate() 时退化为"只弹栈不导航"的空操作（历史缺陷：登录成功后弹空回退栈白屏）。
 * 这里强制每个 action 必须显式声明目的地。
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NavigationGraphTest {

    @Test
    fun everyActionDeclaresDestination() {
        val context = ApplicationProvider.getApplicationContext<Application>()
        val graph = NavInflater(context).inflate(R.navigation.nav_graph)
        val visited = HashSet<Int>()
        walk(graph, visited)
        assertTrue("nav_graph 未包含任何目的地", visited.isNotEmpty())
    }

    private fun walk(node: NavDestination, visited: MutableSet<Int>) {
        if (!visited.add(node.id)) return
        node.actions().forEach { (actionId, action) ->
            assertTrue(
                "目的地 ${node.id} 下的 action ${actionId} 缺 app:destination" +
                    "（destinationId=${action.destinationId}，运行时会退化为只弹栈的无效导航）",
                action.destinationId != 0
            )
        }
        if (node is NavGraph) {
            for (i in 0 until node.nodes.size()) {
                node.nodes.valueAt(i)?.let { walk(it, visited) }
            }
        }
    }

    /**
     * NavDestination.actions 为私有字段（SparseArrayCompat<NavAction>，键为 action id）：
     * 仅测试反射获取，不动生产 API。NavAction 在 2.7.6 无公开 id 属性，action id 取 SparseArray 的键。
     */
    private fun NavDestination.actions(): List<Pair<Int, NavAction>> {
        val field = NavDestination::class.java.getDeclaredField("actions")
        field.isAccessible = true
        val sparse = field.get(this) as SparseArrayCompat<*>
        return (0 until sparse.size()).map { i ->
            sparse.keyAt(i) to (sparse.valueAt(i) as NavAction)
        }
    }
}
