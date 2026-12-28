import React, { useState, useEffect, useCallback, useRef, useMemo } from 'react';
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query';
import { indexedDBService, Task, Category } from './services/indexedDB';
import { apiService, accountScopeFor } from './services/api';
import { syncManager } from './services/syncManager';
import { websocketService } from './services/websocket';
import AdminPanel from './components/admin/AdminPanel';
import DevicePairing from './components/DevicePairing';
import BatchDeleteDialog from './components/BatchDeleteDialog';
import UndoToast from './components/UndoToast';
import ImportDialog from './components/ImportDialog';
import ErrorBoundary from './components/common/ErrorBoundary';
import ConfirmDialog from './components/common/ConfirmDialog';
import Header from './components/layout/Header';
import LoginPage from './components/auth/LoginPage';
import ChangePasswordModal from './components/auth/ChangePasswordModal';
import TaskList from './components/tasks/TaskList';
import TaskForm from './components/tasks/TaskForm';
import TaskEditModal from './components/tasks/TaskEditModal';
import TaskFilter, { FilterState } from './components/tasks/TaskFilter';
import CategoryTabs from './components/tasks/CategoryTabs';
import CategoryManager from './components/tasks/CategoryManager';
import Pagination from './components/tasks/Pagination';
import BatchActionBar from './components/tasks/BatchActionBar';
import ConflictsModal from './components/tasks/ConflictsModal';
import NotificationSystem from './components/NotificationSystem';
import { safeStorage } from './utils/safeStorage';
import { getAccountRevision, setAccountScope, tokenUserId } from './utils/accountScope';
import { makeUniqueId } from './utils/uniqueId';
import { useDebouncedValue } from './utils/debounce';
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
  const activation = useRef(0);
  const [isAdmin, setIsAdmin] = useState(false);
  const [showAdminPanel, setShowAdminPanel] = useState(false);
  const [mustChangePassword, setMustChangePassword] = useState(false);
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
    category: '',
    search: '',
    sortBy: 'created_at',
    sortOrder: 'desc',
  });
  // 搜索框高频输入：UI 即时响应（filters.search），网络请求按 300ms 防抖值触发，
  // 避免每击键一次 /tasks 请求。queryFilters 仅依赖稳定字段，输入期间引用不变，
  // React Query 的 queryKey 不抖动
  const debouncedSearch = useDebouncedValue(filters.search, 300);
  const queryFilters = useMemo(
    () => ({
      status: filters.status,
      priority: filters.priority,
      category: filters.category,
      search: debouncedSearch,
      sortBy: filters.sortBy,
      sortOrder: filters.sortOrder,
    }),
    [filters.status, filters.priority, filters.category, filters.sortBy, filters.sortOrder, debouncedSearch]
  );
  // 分类本地缓存（IndexedDB 按账号隔离；登录/每轮同步前拉取刷新，失败沿用旧缓存）
  const [categories, setCategories] = useState<Category[]>([]);
  const [showCategoryManager, setShowCategoryManager] = useState(false);

  // 拉取服务端分类列表刷新本地缓存：失败时沿用旧缓存（离线可用），不阻断账号激活。
  // 须先于 activateAccount 声明（其 deps 直接引用本回调，渲染期求值不可命中 TDZ）
  const loadCategories = useCallback(async () => {
    try {
      setCategories(await indexedDBService.getCategories());
    } catch {
      // 本地库不可用（如隐私模式）时从空列表开始
    }
    try {
      const list = await apiService.getCategories();
      setCategories(list);
      await indexedDBService.saveCategories(list);
    } catch {
      // 拉取失败（离线/网络错误）：保留上面已回读的本地缓存值
    }
  }, []);

  const activateAccount = useCallback(async (token: string) => {
    const attempt = ++activation.current;
    const user = await apiService.getCurrentUser();
    if (attempt !== activation.current) return false;
    if (!Number.isSafeInteger(user.id) || user.id <= 0) throw new Error('无法验证账号身份');
    const currentToken = safeStorage.get('access_token') ?? token;
    const subject = tokenUserId(currentToken);
    if (subject !== null && subject !== String(user.id)) throw new Error('会话已切换');
    const scope = accountScopeFor(user.id);
    setAccountScope(scope, String(user.id));
    await indexedDBService.init(scope);
    if (attempt !== activation.current) return false;
    const localTasks = await indexedDBService.getTasksByUser('current-user');
    if (attempt !== activation.current) return false;
    setTasks(localTasks.filter(t => !t.is_deleted));
    safeStorage.set('user_email', user.email);
    setIsAdmin(user.role === 'admin');
    setMustChangePassword(!!user.must_change_password);
    setAuthToken(currentToken);
    syncManager.startAutoSync(30000);
    void loadCategories();
    return true;
  }, [loadCategories]);

  useEffect(() => {
    let cancelled = false;
    const start = (async () => {
      let token = safeStorage.get('access_token');
      if (!token) {
        // 页面刷新后冷启动（内存令牌为空）：靠 HttpOnly refresh cookie 探测重建一次
        // （probe 模式：无 cookie 属正常未登录态，拦截器不强制登出、不跳转）
        try {
          await apiService.refreshToken(true);
          token = safeStorage.get('access_token');
        } catch {
          // 忽略：走登录页
        }
      }
      if (cancelled || !token) return false;
      return activateAccount(token);
    })();
    void start.catch(error => {
      if (!cancelled) {
        console.error('无法恢复账号会话:', error);
        setAccountScope(null);
        indexedDBService.close();
        safeStorage.clearAppSession();
      }
    }).finally(() => { if (!cancelled) setIsLoading(false); });

    // Online/offline listeners
    const handleOnline = () => setIsOnline(true);
    const handleOffline = () => setIsOnline(false);

    window.addEventListener('online', handleOnline);
    window.addEventListener('offline', handleOffline);

    return () => {
      cancelled = true;
      activation.current++;
      setAccountScope(null);
      syncManager.stopAutoSync();
      indexedDBService.close();
      window.removeEventListener('online', handleOnline);
      window.removeEventListener('offline', handleOffline);
    };
  }, [activateAccount]);

  // 服务端任务列表：随登录态、分页与筛选条件自动拉取（搜索走防抖值）
  const tasksQuery = useQuery({
    queryKey: ['tasks', authToken, page, queryFilters],
    queryFn: () => apiService.getTasks({
      page,
      page_size: PAGE_SIZE,
      status: queryFilters.status || undefined,
      priority: queryFilters.priority || undefined,
      category: queryFilters.category || undefined,
      search: queryFilters.search || undefined,
      sort_by: queryFilters.sortBy,
      sort_order: queryFilters.sortOrder,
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
        const revision = getAccountRevision();
        indexedDBService.getPendingDeltas().then((pending) => {
          if (revision === getAccountRevision() && pending.length === 0) setTasks([]);
        }).catch(() => {});
      } else {
        setTasks(mapped);
      }
    }
  }, [authToken, tasksQuery.data]);

  // 服务器侧数据变更后刷新任务列表缓存（撤销/导入/手动同步等）
  const refreshTasks = useCallback(() => {
    queryClient.invalidateQueries({ queryKey: ['tasks'] });
  }, []);

  // 分类管理成功后的本地即时生效（不等下一轮同步）：
  // 删除分类时本地任务归"未分类"并刷新列表，与服务端归零语义一致
  const handleCategoryDeleted = useCallback(async (deleted: Category, next: Category[]) => {
    setCategories(next);
    await indexedDBService.saveCategories(next);
    await indexedDBService.zeroTasksInCategory(deleted.id);
    setTasks(prev => prev.map(t => (t.category_id === deleted.id ? { ...t, category_id: 0 } : t)));
    refreshTasks();
  }, [refreshTasks]);

  const handleCategoriesChanged = useCallback(async (next: Category[]) => {
    setCategories(next);
    await indexedDBService.saveCategories(next);
  }, []);

  // 同步成功后刷新列表缓存：服务端生成的循环任务、其他设备变更需要重新拉取
  // 分类列表同步刷新：他端增删改分类后，本端 Tab/表单/徽章保持一致
  useEffect(() => {
    const onSynced = () => {
      refreshTasks();
      void loadCategories();
    };
    window.addEventListener('todoapp:synced', onSynced);
    return () => window.removeEventListener('todoapp:synced', onSynced);
  }, [refreshTasks, loadCategories]);

  // 筛选/搜索/排序变化时重置回第 1 页
  const handleFilterChange = (next: FilterState) => {
    setFilters(next);
    setPage(1);
  };

  const handleLoginSuccess = async (token: string) => {
    try {
      if (await activateAccount(token)) void syncManager.sync().catch(console.error);
    } catch (error) {
      setAccountScope(null);
      indexedDBService.close();
      safeStorage.clearAppSession();
      throw error;
    }
  };

  const enqueueTaskChange = useCallback(async (
    task: Task,
    op: 'update' | 'delete',
    payload: Record<string, unknown>
  ) => {
    if (authToken) await syncManager.enqueueTaskMutation(task, op, payload);
  }, [authToken]);

  const handleAddTaskFromForm = useCallback(async (title: string, categoryId = 0) => {
    const revision = getAccountRevision();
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
      category_id: categoryId,
      is_deleted: false,
      last_modified: now,
    };

    await indexedDBService.addTask(localTask);
    if (revision !== getAccountRevision()) return;
    setTasks(prev => [...prev, localTask as Task]);

    if (authToken) {
      await syncManager.enqueueLocalChange('insert', {
        local_id: tempId,
        title: title,
        status: 'todo',
        priority: 'medium',
        category_id: categoryId,
      }, 1);
    }
  }, [authToken]);

  // memo 化的 TaskList 要求回调引用稳定：任意状态变化（如搜索输入）不得
  // 因 handler 重建击穿 memo 导致全量重渲染
  const handleToggleStatus = useCallback(async (task: Task) => {
    const revision = getAccountRevision();
    const newStatus = task.status === 'done' ? 'todo' : 'done';
    const now = new Date().toISOString();
    // 完成时间以服务端为唯一事实源：本地乐观更新按同语义（done→记录，取消→清除）
    const completedAt = newStatus === 'done' ? now : undefined;

    await indexedDBService.updateTask(task.local_id, {
      status: newStatus,
      completed_at: completedAt,
    });
    if (revision !== getAccountRevision()) return;

    setTasks(prev => prev.map(t => 
      t.local_id === task.local_id 
        ? { ...t, status: newStatus, completed_at: completedAt }
        : t
    ));

    if (authToken) {
      // client_version 语义：客户端所见版本号（服务端据此做乐观并发校验）
      await enqueueTaskChange(task, 'update', { status: newStatus });
    }
  }, [authToken, enqueueTaskChange]);

  const handleSaveTask = useCallback(async (updates: Partial<Task>) => {
    const revision = getAccountRevision();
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
    if (revision !== getAccountRevision()) return;
    setTasks(prev => prev.map(t =>
      t.local_id === editingTask.local_id ? { ...t, ...patch } : t
    ));
    setEditingTask(null);

    if (authToken) {
      await enqueueTaskChange(editingTask, 'update', { ...updates });
    }
  }, [editingTask, authToken, enqueueTaskChange]);

  // 手动排序：拖拽落点以中点插入法计算新 sort_order，仅产生一条 update delta；
  // 服务端分页/筛选下取可视相邻项中点仍等价于全局正确位置
  const handleReorderTasks = useCallback(async (draggedLocalId: string, targetLocalId: string) => {
    const revision = getAccountRevision();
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
    if (revision !== getAccountRevision()) return;
    if (authToken) {
      await enqueueTaskChange(patched, 'update', { sort_order: newSortOrder });
    }
  }, [tasks, authToken, enqueueTaskChange]);

  const [confirmDeleteTask, setConfirmDeleteTask] = useState<Task | null>(null);

  // 删除确认统一走 ConfirmDialog：先上报再确认，原生对话框会阻塞整页且样式生硬。
  // memo 化的 TaskList 要求回调引用稳定（含 onDeleteTask），否则搜索输入仍会击穿 memo
  const handleDeleteTask = useCallback((task: Task) => {
    setConfirmDeleteTask(task);
  }, []);

  const executeDeleteTask = useCallback(async (task: Task) => {
    try {
      const revision = getAccountRevision();
      await indexedDBService.deleteTask(task.local_id);
      if (revision !== getAccountRevision()) return;
      setTasks(prev => prev.filter(t => t.local_id !== task.local_id));

      if (authToken) {
        await enqueueTaskChange(task, 'delete', {});
      }
    } catch (error) {
      console.error('删除任务失败:', error);
      toast.error('删除任务失败');
    } finally {
      // 无论成功/失败/账号切换提前返回，对话框都要关闭，避免旧账号任务的确认框滞留界面
      setConfirmDeleteTask(null);
    }
  }, [authToken, enqueueTaskChange]);

  const toggleTaskSelection = useCallback((localId: string, checked: boolean) => {
    const newSelected = new Set(selectedTasks);
    if (checked) {
      newSelected.add(localId);
    } else {
      newSelected.delete(localId);
      setSelectAll(false);
    }
    setSelectedTasks(newSelected);
  }, [selectedTasks]);

  const handleSelectAll = (checked: boolean) => {
    setSelectAll(checked);
    if (checked) {
      const allIds = tasks.map(t => t.local_id);
      setSelectedTasks(new Set(allIds));
    } else {
      setSelectedTasks(new Set());
    }
  };

  const handleBatchDelete = useCallback(async () => {
    const revision = getAccountRevision();
    if (!authToken) {
      toast.error('请先登录');
      setShowBatchConfirm(false);
      return;
    }

    const selectedTasksArr = Array.from(selectedTasks);
    if (selectedTasksArr.length === 0) {
      toast.error('请先选择要删除的任务');
      return;
    }

    const tasksToDelete = tasks.filter(t => selectedTasks.has(t.local_id));
    const taskIds = tasksToDelete.map(t => t.server_id).filter((id): id is number => typeof id === 'number') as number[];

    try {
      // 不使用全局 setIsLoading：整页 Loading 会卸载 Header/NotificationSystem，
      // 每次批删都拆掉并重建 WebSocket。确认弹窗自带 loading 态即可
      // 服务端单次批量删除上限 500：超限分片调用，避免整批 400 无响应
      const CHUNK = 500;
      const chunks: number[][] = [];
      for (let i = 0; i < taskIds.length; i += CHUNK) {
        chunks.push(taskIds.slice(i, i + CHUNK));
      }
      await Promise.all(chunks.map(chunk => apiService.batchDeleteTasks(chunk)));
      if (revision !== getAccountRevision()) return;
      setShowBatchConfirm(false);

      // 从IndexedDB和state中移除任务
      await Promise.all(tasksToDelete.map(t => indexedDBService.deleteTask(t.local_id)));
      if (revision !== getAccountRevision()) return;
      // 只有服务端已经删除的任务可以直接清理待发队列。
      // 本地新任务的 insert 可能已发出但尚未收到回执，须保留后续 delete。
      await Promise.all(tasksToDelete.filter(t => !t.server_id).map(t => enqueueTaskChange(t, 'delete', {})));
      if (revision !== getAccountRevision()) return;
      try {
        await indexedDBService.clearDeltasByTask({
          localIds: tasksToDelete.filter(t => t.server_id).map(t => t.local_id),
          serverIds: taskIds,
        });
      } catch (err) {
        console.error('清理待同步增量失败:', err);
      }
      if (revision !== getAccountRevision()) return;
      setTasks(prev => prev.filter(t => !selectedTasksArr.includes(t.local_id)));

      // 设置可撤销的taskIds
      setUndoTaskIds(taskIds);
      setSelectedTasks(new Set());
      setSelectAll(false);

    } catch (error: unknown) {
      console.error('Batch delete failed:', error);
      toast.error('批量删除失败');
      setShowBatchConfirm(false);
    }
  }, [authToken, selectedTasks, tasks, enqueueTaskChange]);

  const handleManualSync = async () => {
    if (!authToken) {
      toast.error('请先登录');
      return;
    }

    setIsSyncing(true);
    try {
      await syncManager.sync();
      refreshTasks();
    } catch (error) {
      console.error('Sync failed:', error);
      toast.error('同步失败，请重试');
    } finally {
      setIsSyncing(false);
    }
  };

  const handleImport = async () => {
    if (!authToken) {
      toast.error('请先登录');
      return;
    }
    setShowImport(true);
  };

  const handleLogout = async () => {
    setIsLoading(true);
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

    // The account-scoped queue remains available after the same user signs in again.
    setAccountScope(null);
    syncManager.stopAutoSync();
    websocketService.disconnect();
    indexedDBService.close();
    await queryClient.cancelQueries();
    queryClient.clear();
    await apiService.logout();
    safeStorage.clearAppSession();
    setEditingTask(null);
    setSelectedTasks(new Set());
    setSelectAll(false);
    setUndoTaskIds([]);
    setShowPairing(false);
    setShowImport(false);
    setShowBatchConfirm(false);
    setPagination(null);
    setAuthToken(null);
    setTasks([]);
    setIsAdmin(false);
    setShowAdminPanel(false);
    setMustChangePassword(false);
    setIsLoading(false);
  };

  // 改密成功后旧令牌已失效：换新令牌续会话（服务端已在改密响应中签发新会话）
  const handlePasswordChanged = useCallback((newToken: string) => {
    setAuthToken(newToken);
    setMustChangePassword(false);
    queryClient.invalidateQueries();
    toast.success('密码修改成功');
  }, []);

  if (isLoading) {
    return <div className="loading">Loading...</div>;
  }

  // 账号级强制改密：优先于管理面板/主界面展示，不可关闭直至改密成功
  if (mustChangePassword && authToken) {
    return <ChangePasswordModal onCompleted={handlePasswordChanged} />;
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
        <CategoryTabs
          categories={categories}
          active={filters.category}
          onChange={(value) => handleFilterChange({ ...filters, category: value })}
          onManage={() => setShowCategoryManager(true)}
          manageable={isOnline}
        />
        <TaskForm onAddTask={handleAddTaskFromForm} categories={categories} />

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
          categories={categories}
        />
      </main>

      {editingTask && (
        <TaskEditModal
          task={editingTask}
          onSave={handleSaveTask}
          onClose={() => setEditingTask(null)}
          categories={categories}
        />
      )}

      {showCategoryManager && (
        <CategoryManager
          categories={categories}
          onChanged={(next) => void handleCategoriesChanged(next)}
          onDeleted={(deleted, next) => void handleCategoryDeleted(deleted, next)}
          onClose={() => setShowCategoryManager(false)}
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

      {confirmDeleteTask && (
        <ConfirmDialog
          title="删除任务"
          message={`确定要删除任务"${confirmDeleteTask.title}"吗？`}
          confirmText="删除"
          onConfirm={() => void executeDeleteTask(confirmDeleteTask)}
          onCancel={() => setConfirmDeleteTask(null)}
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
