import React, { useState, useEffect, useCallback } from 'react';
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query';
import { indexedDBService, Task } from './services/indexedDB';
import { apiService } from './services/api';
import { syncManager } from './services/syncManager';
import { websocketService } from './services/websocket';
import AdminPanel from './components/admin/AdminPanel';
import DevicePairing from './components/DevicePairing';
import BatchDeleteDialog from './components/BatchDeleteDialog';
import UndoToast from './components/UndoToast';
import ImportDialog from './components/ImportDialog';
import ErrorBoundary from './components/common/ErrorBoundary';
import Header from './components/layout/Header';
import LoginPage from './components/auth/LoginPage';
import TaskList from './components/tasks/TaskList';
import TaskForm from './components/tasks/TaskForm';
import TaskEditModal from './components/tasks/TaskEditModal';
import TaskFilter, { FilterState } from './components/tasks/TaskFilter';
import Pagination from './components/tasks/Pagination';
import BatchActionBar from './components/tasks/BatchActionBar';
import ConflictsModal from './components/tasks/ConflictsModal';
import NotificationSystem from './components/NotificationSystem';
import { clearDeviceKey } from './utils/crypto';
import { makeUniqueId } from './utils/uniqueId';
import { clearWebDeviceId } from './services/deviceKey';
import { toast, ToastContainer } from 'react-toastify';
import 'react-toastify/dist/ReactToastify.css';
import './App.css';

// 服务端数据统一交由 React Query 管理拉取、缓存与重试
const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: 1,
      refetchOnWindowFocus: false,
      staleTime: 10_000,
    },
  },
});

// 服务端任务 DTO：主键字段为 id，本地模型使用 server_id
type ServerTaskDTO = Task & { id?: number };

const toClientTask = (t: ServerTaskDTO): Task => {
  const { id, ...rest } = t;
  return { ...rest, server_id: id ?? rest.server_id };
};

const AppContent: React.FC = () => {
  const [tasks, setTasks] = useState<Task[]>([]);
  const [isOnline, setIsOnline] = useState(navigator.onLine);
  const [isSyncing, setIsSyncing] = useState(false);
  const [isLoading, setIsLoading] = useState(true);
  const [authToken, setAuthToken] = useState<string | null>(null);
  const [isAdmin, setIsAdmin] = useState(false);
  const [showAdminPanel, setShowAdminPanel] = useState(false);
  const [showPairing, setShowPairing] = useState(false);
  const [showImport, setShowImport] = useState(false);
  const [showBatchConfirm, setShowBatchConfirm] = useState(false);
  const [undoTaskIds, setUndoTaskIds] = useState<number[]>([]);
  const [selectedTasks, setSelectedTasks] = useState<Set<string>>(new Set());
  const [selectAll, setSelectAll] = useState(false);
  const [editingTask, setEditingTask] = useState<Task | null>(null);
  const [page, setPage] = useState(1);
  const [pagination, setPagination] = useState<{ page: number; pages: number; total: number } | null>(null);
  const PAGE_SIZE = 20;
  const [filters, setFilters] = useState<FilterState>({
    status: '',
    priority: '',
    search: '',
    sortBy: 'created_at',
    sortOrder: 'desc',
  });

  // Initialize IndexedDB and load data
  useEffect(() => {
    const initializeApp = async () => {
      try {
        await indexedDBService.init();

        // Check for existing auth token
        const token = localStorage.getItem('access_token');
        if (token) {
          setAuthToken(token);
          // 刷新/二次进入时也要恢复管理员标识，否则管理入口在已登录刷新后消失
          checkAdminStatus();
        }

        // 离线兜底：先用本机已保存的任务渲染首屏（离线刷新/弱网时服务端拉取会失败），
        // 服务端结果到达后再覆盖
        try {
          const localTasks = await indexedDBService.getTasksByUser('current-user');
          const visible = localTasks.filter(t => !t.is_deleted);
          if (visible.length > 0) {
            setTasks(visible);
          }
        } catch (err) {
          console.error('读取本地任务失败:', err);
        }

        // Start auto-sync
        syncManager.startAutoSync(30000);
      } catch (error) {
        console.error('Failed to initialize app:', error);
      } finally {
        setIsLoading(false);
      }
    };

    initializeApp();

    // Online/offline listeners
    const handleOnline = () => setIsOnline(true);
    const handleOffline = () => setIsOnline(false);

    window.addEventListener('online', handleOnline);
    window.addEventListener('offline', handleOffline);

    return () => {
      window.removeEventListener('online', handleOnline);
      window.removeEventListener('offline', handleOffline);
    };
  }, []);

  // 服务端任务列表：随登录态、分页与筛选条件自动拉取
  const tasksQuery = useQuery({
    queryKey: ['tasks', authToken, page, filters],
    queryFn: () => apiService.getTasks({
      page,
      page_size: PAGE_SIZE,
      status: filters.status || undefined,
      priority: filters.priority || undefined,
      search: filters.search || undefined,
      sort_by: filters.sortBy,
      sort_order: filters.sortOrder,
    }),
    enabled: !!authToken,
  });

  useEffect(() => {
    if (tasksQuery.error) {
      console.error('Failed to load tasks:', tasksQuery.error);
    }
  }, [tasksQuery.error]);

  useEffect(() => {
    if (authToken && tasksQuery.data) {
      // 映射服务端主键并合并进 IndexedDB，
      // 使其他设备创建的任务在本端也能编辑/删除并参与冲突回放
      const mapped = tasksQuery.data.tasks
        .filter((t: ServerTaskDTO) => !t.is_deleted)
        .map(toClientTask);
      setPagination(tasksQuery.data.pagination || null);
      syncManager.reconcileServerTasks(mapped).catch(() => {});

      // 服务端本页为空但本地有未上报变更时，保留启动时的本地回读，
      // 避免离线任务在等待同步期间被空列表抹掉（≤30s 白屏闪烁）
      if (mapped.length === 0) {
        indexedDBService.getPendingDeltas().then((pending) => {
          if (pending.length === 0) setTasks([]);
        }).catch(() => setTasks([]));
      } else {
        setTasks(mapped);
      }
    }
  }, [authToken, tasksQuery.data]);

  // 服务器侧数据变更后刷新任务列表缓存（撤销/导入/手动同步等）
  const refreshTasks = useCallback(() => {
    queryClient.invalidateQueries({ queryKey: ['tasks'] });
  }, []);

  // 同步成功后刷新列表缓存：服务端生成的循环任务、其他设备变更需要重新拉取
  useEffect(() => {
    const onSynced = () => refreshTasks();
    window.addEventListener('todoapp:synced', onSynced);
    return () => window.removeEventListener('todoapp:synced', onSynced);
  }, [refreshTasks]);

  // 筛选/搜索/排序变化时重置回第 1 页
  const handleFilterChange = (next: FilterState) => {
    setFilters(next);
    setPage(1);
  };

  const handleLoginSuccess = async (token: string) => {
    setAuthToken(token);
    const usersResponse = await apiService.getCurrentUser().catch(() => null);
    if (usersResponse) {
      // 账号切换检测：强制登出（被动 401）保留本地数据，其归属标记为上一账号的
      // user_email；切换到其他账号时残留数据会污染新账号，确认后清理
      // （用户取消确认则自行承担风险；同一账号重新登录 localEmail 相等，数据无缝续传）
      const localEmail = localStorage.getItem('user_email');
      if (usersResponse.email !== localEmail && (await indexedDBService.hasLocalData())) {
        if (window.confirm('检测到属于其他账号的本地数据，将清理后继续。是否继续？')) {
          await indexedDBService.clearAllLocalData();
        }
      }
      localStorage.setItem('user_email', usersResponse.email);
      setIsAdmin(usersResponse.email.includes('admin') || usersResponse.email === 'admin@example.com');
    } else {
      setIsAdmin(false);
    }
    // 登出会停止后台同步；同页重新登录后必须重启，否则离线数据不再自动上报
    syncManager.startAutoSync(30000);
    await syncManager.sync();
  };

  const checkAdminStatus = async () => {
    try {
      const usersResponse = await apiService.getCurrentUser();
      localStorage.setItem('user_email', usersResponse.email);
      setIsAdmin(usersResponse.email.includes('admin') || usersResponse.email === 'admin@example.com');
    } catch (error) {
      setIsAdmin(false);
    }
  };

  // 服务端任务变更统一入队入口：入队前从 IndexedDB 读取最新同步元数据
  // （insert 回执/版本回写只落 IndexedDB，React state 可能滞后一个同步周期）
  const enqueueTaskChange = useCallback(async (
    task: Task,
    op: 'update' | 'delete',
    payload: Record<string, unknown>
  ) => {
    if (!authToken) return;
    const fresh = await indexedDBService.getTaskByLocalId(task.local_id);
    const serverId = fresh?.server_id ?? task.server_id;
    if (!serverId) {
      // 服务端 ID 未知（如离线创建尚未同步）：把变更合并进待发送的 insert 增量，
      // 避免产生无法上报的孤儿更新；删除则直接取消该 insert
      const pending = await indexedDBService.getPendingDeltas();
      const insertDelta = pending.find(d => d.op === 'insert' && d.payload.local_id === task.local_id);
      if (!insertDelta?.id) return;
      if (op === 'delete') {
        await indexedDBService.clearDelta(insertDelta.id);
      } else {
        await indexedDBService.updateDelta(insertDelta.id, payload);
      }
      return;
    }
    await syncManager.enqueueLocalChange(op, { ...payload, id: serverId }, fresh?.server_version ?? task.server_version);
  }, [authToken]);

  const handleAddTaskFromForm = useCallback(async (title: string) => {
    if (!title.trim()) return;

    const now = new Date().toISOString();
    // 随机唯一标识：Date.now() 同毫秒创建的多个任务会共享 local_id 互相覆盖
    const tempId = makeUniqueId('local');
    
    const localTask = {
      local_id: tempId,
      user_id: 'current-user',
      server_version: 0,
      title: title,
      description: '',
      status: 'todo' as const,
      priority: 'medium' as const,
      is_deleted: false,
      last_modified: now,
    };

    await indexedDBService.addTask(localTask);
    setTasks(prev => [...prev, localTask as Task]);

    if (authToken) {
      await syncManager.enqueueLocalChange('insert', {
        local_id: tempId,
        title: title,
        status: 'todo',
        priority: 'medium',
      }, 1);
    }
  }, [authToken]);

  const handleToggleStatus = async (task: Task) => {
    const newStatus = task.status === 'done' ? 'todo' : 'done';
    const now = new Date().toISOString();
    // 完成时间以服务端为唯一事实源：本地乐观更新按同语义（done→记录，取消→清除）
    const completedAt = newStatus === 'done' ? now : undefined;

    await indexedDBService.updateTask(task.local_id, {
      status: newStatus,
      completed_at: completedAt,
    });

    setTasks(prev => prev.map(t => 
      t.local_id === task.local_id 
        ? { ...t, status: newStatus, completed_at: completedAt }
        : t
    ));

    if (authToken) {
      // client_version 语义：客户端所见版本号（服务端据此做乐观并发校验）
      await enqueueTaskChange(task, 'update', { status: newStatus });
    }
  };

  const handleSaveTask = async (updates: Partial<Task>) => {
    if (!editingTask) return;
    const now = new Date().toISOString();

    const patch: Partial<Task> = { ...updates, last_modified: now };
    if (updates.status === 'done' && editingTask.status !== 'done') {
      patch.completed_at = now;
    } else if (updates.status && updates.status !== 'done') {
      patch.completed_at = undefined;
    }

    // 本地立即生效（offline-first），再入 delta 队列同步
    await indexedDBService.updateTask(editingTask.local_id, patch);
    setTasks(prev => prev.map(t =>
      t.local_id === editingTask.local_id ? { ...t, ...patch } : t
    ));
    setEditingTask(null);

    if (authToken) {
      await enqueueTaskChange(editingTask, 'update', { ...updates });
    }
  };

  // 手动排序：拖拽落点以中点插入法计算新 sort_order，仅产生一条 update delta；
  // 服务端分页/筛选下取可视相邻项中点仍等价于全局正确位置
  const handleReorderTasks = useCallback(async (draggedLocalId: string, targetLocalId: string) => {
    if (draggedLocalId === targetLocalId) return;
    const fromIndex = tasks.findIndex(t => t.local_id === draggedLocalId);
    const toIndex = tasks.findIndex(t => t.local_id === targetLocalId);
    if (fromIndex < 0 || toIndex < 0) return;

    const next = [...tasks];
    const [moved] = next.splice(fromIndex, 1);
    next.splice(toIndex, 0, moved);

    const prev = next[toIndex - 1];
    const follow = next[toIndex + 1];
    let newSortOrder: number;
    if (prev && follow) {
      newSortOrder = ((prev.sort_order ?? 0) + (follow.sort_order ?? 0)) / 2;
    } else if (prev) {
      newSortOrder = (prev.sort_order ?? 0) + 1000;
    } else if (follow) {
      newSortOrder = (follow.sort_order ?? 0) - 1000;
    } else {
      newSortOrder = 0;
    }

    const patched: Task = { ...moved, sort_order: newSortOrder };
    setTasks(next.map(t => (t.local_id === moved.local_id ? patched : t)));

    // 本地立即生效（offline-first），再入 delta 队列同步
    await indexedDBService.updateTask(moved.local_id, { sort_order: newSortOrder });
    if (authToken) {
      await enqueueTaskChange(patched, 'update', { sort_order: newSortOrder });
    }
  }, [tasks, authToken, enqueueTaskChange]);

  const handleDeleteTask = async (task: Task) => {
    const confirmed = window.confirm(`确定要删除任务"${task.title}"吗？`);
    if (!confirmed) {
      return;
    }
    
    await indexedDBService.deleteTask(task.local_id);
    setTasks(prev => prev.filter(t => t.local_id !== task.local_id));

    if (authToken) {
      await enqueueTaskChange(task, 'delete', {});
    }
  };

  const toggleTaskSelection = (localId: string, checked: boolean) => {
    const newSelected = new Set(selectedTasks);
    if (checked) {
      newSelected.add(localId);
    } else {
      newSelected.delete(localId);
      setSelectAll(false);
    }
    setSelectedTasks(newSelected);
  };

  const handleSelectAll = (checked: boolean) => {
    setSelectAll(checked);
    if (checked) {
      const allIds = tasks.map(t => t.local_id);
      setSelectedTasks(new Set(allIds));
    } else {
      setSelectedTasks(new Set());
    }
  };

  const handleBatchDelete = async () => {
    if (!authToken) {
      alert('Please login first');
      setShowBatchConfirm(false);
      return;
    }

    const selectedTasksArr = Array.from(selectedTasks);
    if (selectedTasksArr.length === 0) {
      alert('请先选择要删除的任务');
      return;
    }

    const tasksToDelete = tasks.filter(t => selectedTasks.has(t.local_id));
    const taskIds = tasksToDelete.map(t => t.server_id).filter((id): id is number => typeof id === 'number') as number[];

    try {
      setIsLoading(true);
      // 服务端单次批量删除上限 500：超限分片调用，避免整批 400 无响应
      const CHUNK = 500;
      const chunks: number[][] = [];
      for (let i = 0; i < taskIds.length; i += CHUNK) {
        chunks.push(taskIds.slice(i, i + CHUNK));
      }
      await Promise.all(chunks.map(chunk => apiService.batchDeleteTasks(chunk)));
      setShowBatchConfirm(false);

      // 从IndexedDB和state中移除任务
      await Promise.all(tasksToDelete.map(t => indexedDBService.deleteTask(t.local_id)));
      // 清理这些任务的待同步增量，避免残留 delta 在下次同步时与已删除任务冲突。
      // 需同时按 local_id（insert 增量）与 server_id（update/delete 增量）两个维度匹配
      // 清理失败不影响删除主流程（服务端删除与本地软删除已生效），仅记录日志
      try {
        await indexedDBService.clearDeltasByTask({
          localIds: tasksToDelete.map(t => t.local_id),
          serverIds: taskIds,
        });
      } catch (err) {
        console.error('清理待同步增量失败:', err);
      }
      setTasks(prev => prev.filter(t => !selectedTasksArr.includes(t.local_id)));

      // 设置可撤销的taskIds
      setUndoTaskIds(taskIds);
      setSelectedTasks(new Set());
      setSelectAll(false);

    } catch (error: unknown) {
      console.error('Batch delete failed:', error);
      alert('批量删除失败');
      setShowBatchConfirm(false);
    } finally {
      setIsLoading(false);
    }
  };

  const handleUndo = async () => {
    try {
      setIsLoading(true);
      await Promise.all(undoTaskIds.map(id => apiService.restoreTask(id)));

      // 撤销后刷新任务列表
      refreshTasks();

      setUndoTaskIds([]);
    } catch (error) {
      console.error('Undo failed:', error);
      alert('撤销失败');
    } finally {
      setIsLoading(false);
    }
  };

  const handleManualSync = async () => {
    if (!authToken) {
      alert('Please login first');
      return;
    }

    setIsSyncing(true);
    try {
      await syncManager.sync();
      refreshTasks();
    } catch (error) {
      console.error('Sync failed:', error);
      alert('Sync failed. Please try again.');
    } finally {
      setIsSyncing(false);
    }
  };

  const handleImport = async () => {
    if (!authToken) {
      alert('Please login first');
      return;
    }
    setShowImport(true);
  };

  const handleLogout = async () => {
    // 先停止自动同步，避免后台同步与登出清理竞争；实时连接暂保留，
    // 用户取消登出时连接仍可用，无需重连
    syncManager.stopAutoSync();

    // 登出前限时冲刷未同步的本地变更(超时/失败均不阻塞登出)
    let syncTimer = 0;
    try {
      await Promise.race([
        syncManager.sync(),
        new Promise<void>((_, reject) => {
          syncTimer = window.setTimeout(() => reject(new Error('logout sync timeout')), 5000);
        }),
      ]);
    } catch {
      // 忽略:登出不因同步失败而阻塞
    } finally {
      clearTimeout(syncTimer);
    }

    // 冲刷未清空时仍有未同步增量，直接清理会静默丢数据：确认后再登出，
    // 取消则恢复自动同步保持会话
    const pending = await indexedDBService.getPendingDeltas();
    if (pending.length > 0 && !window.confirm(`有 ${pending.length} 条本地变更尚未同步，登出后丢失。继续登出？`)) {
      syncManager.startAutoSync(30000);
      return;
    }

    websocketService.disconnect();
    await apiService.logout();
    clearDeviceKey();
    clearWebDeviceId();

    // 清空本地全部任务/增量/冲突/同步元数据，避免下一个账号看到上一账号残留数据
    await indexedDBService.clearAllLocalData();
    // user_email 是本地数据归属标记，主动登出清除本地数据后必须一并移除
    localStorage.removeItem('user_email');

    setAuthToken(null);
    setTasks([]);
    setIsAdmin(false);
    setShowAdminPanel(false);
  };

  if (isLoading) {
    return <div className="loading">Loading...</div>;
  }

  if (showAdminPanel) {
    return <AdminPanel onBack={() => setShowAdminPanel(false)} />;
  }

  if (!authToken) {
    return <LoginPage onSuccess={handleLoginSuccess} />;
  }

  return (
    <div className="app">
      <Header
        isOnline={isOnline}
        isSyncing={isSyncing}
        onLogout={handleLogout}
        onOpenAdmin={() => setShowAdminPanel(true)}
        onOpenPairing={() => setShowPairing(true)}
        onOpenImport={() => setShowImport(true)}
        isAdmin={isAdmin}
        bell={authToken ? <NotificationSystem token={authToken} /> : undefined}
      />

      <main className="app-main">
        <TaskFilter filters={filters} onFilterChange={handleFilterChange} />
        <TaskForm onAddTask={handleAddTaskFromForm} />

        {pagination && (
          <Pagination
            page={page}
            pages={pagination.pages}
            total={pagination.total}
            onChange={setPage}
          />
        )}

        <BatchActionBar
          selectAll={selectAll}
          selectedCount={selectedTasks.size}
          isSyncing={isSyncing}
          isOnline={isOnline}
          onSelectAll={handleSelectAll}
          onBatchDelete={() => setShowBatchConfirm(true)}
          onManualSync={handleManualSync}
        />

        <TaskList
          tasks={tasks}
          onDeleteTask={handleDeleteTask}
          onToggleSelect={toggleTaskSelection}
          onEditTask={setEditingTask}
          onToggleStatus={handleToggleStatus}
          selectedTasks={selectedTasks}
          onReorder={filters.sortBy === 'manual' ? handleReorderTasks : undefined}
        />
      </main>

      {editingTask && (
        <TaskEditModal
          task={editingTask}
          onSave={handleSaveTask}
          onClose={() => setEditingTask(null)}
        />
      )}

      {showPairing && (
        <DevicePairing onClose={() => setShowPairing(false)} />
      )}

      {showBatchConfirm && (
        <BatchDeleteDialog
          isOpen={showBatchConfirm}
          count={selectedTasks.size}
          onConfirm={handleBatchDelete}
          onCancel={() => setShowBatchConfirm(false)}
        />
      )}

      {undoTaskIds.length > 0 && (
        <UndoToast
          taskIds={undoTaskIds}
          onClose={() => setUndoTaskIds([])}
          onUndoComplete={async () => {
            refreshTasks();
            toast.success('已撤销删除');
          }}
        />
      )}

      {showImport && (
        <ImportDialog
          isOpen={showImport}
          onClose={() => setShowImport(false)}
          onImportSuccess={refreshTasks}
        />
      )}
    </div>
  );
};

const App: React.FC = () => {
  return (
    <QueryClientProvider client={queryClient}>
      <ErrorBoundary>
        <AppContent />
        {/* 常驻挂载：保证 syncManager 冲突监听在任意视图（含登录页/加载中）下都生效 */}
        <ConflictsModal />
        {/* 常驻挂载：react-toastify 必须渲染容器，否则全部 toast.success/error 静默失效 */}
        <ToastContainer autoClose={3000} hideProgressBar={false} position="top-center" />
      </ErrorBoundary>
    </QueryClientProvider>
  );
};

export default App;
