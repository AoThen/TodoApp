import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, cleanup, fireEvent, waitFor, act } from '@testing-library/react';
import { safeStorage } from './utils/safeStorage';
import App from './App';

vi.mock('./services/indexedDB', () => ({
  indexedDBService: {
    init: vi.fn(async () => undefined),
    close: vi.fn(),
    getTaskByLocalId: vi.fn(async () => undefined),
    getTaskByServerId: vi.fn(async () => undefined),
    getTasksByUser: vi.fn(async () => []),
    getPendingDeltas: vi.fn(async () => []),
    clearDelta: vi.fn(async () => undefined),
    addTask: vi.fn(async () => undefined),
    updateTask: vi.fn(async () => undefined),
    deleteTask: vi.fn(async () => undefined),
    clearAllTasks: vi.fn(async () => undefined),
    clearAllDeltas: vi.fn(async () => undefined),
    clearAllConflicts: vi.fn(async () => undefined),
    getConflicts: vi.fn(async () => []),
    clearConflict: vi.fn(async () => undefined),
    clearDeltasByLocalIds: vi.fn(async () => undefined),
    clearDeltasByTask: vi.fn(async () => undefined),
    upsertTask: vi.fn(async () => undefined),
    clearAllLocalData: vi.fn(async () => undefined),
    hasLocalData: vi.fn(async () => false),
  },
}));

vi.mock('./services/api', () => ({
  accountScopeFor: (id: number) => `account-${id}`,
  apiService: {
    getTasks: vi.fn(async () => ({ tasks: [], pagination: { page: 1, pages: 1, total: 0 } })),
    getCurrentUser: vi.fn(async () => ({ id: 1, email: 'user@test.local' })),
    login: vi.fn(async () => ({ access_token: 'tok-login' })),
    changePassword: vi.fn(async () => ({ access_token: 'tok-change', expires_in: 900, must_change_password: false })),
    refreshToken: vi.fn(async () => undefined),
    logout: vi.fn(async () => undefined),
    batchDeleteTasks: vi.fn(async () => undefined),
    restoreTask: vi.fn(async () => undefined),
    getClient: vi.fn(() => ({
      get: vi.fn(async () => ({ data: { users: [], pagination: { page: 1, page_size: 10, total: 0, pages: 0, has_prev: false, has_next: false } } })),
      post: vi.fn(async () => ({ data: {} })),
      patch: vi.fn(async () => ({ data: {} })),
      put: vi.fn(async () => ({ data: {} })),
      delete: vi.fn(async () => ({ data: {} })),
    })),
  },
}));

vi.mock('./services/syncManager', () => ({
  syncManager: {
    startAutoSync: vi.fn(),
    stopAutoSync: vi.fn(),
    sync: vi.fn(async () => undefined),
    enqueueLocalChange: vi.fn(async () => undefined),
    enqueueTaskMutation: vi.fn(async () => undefined),
    reconcileServerTasks: vi.fn(async () => undefined),
    onConflicts: vi.fn(),
    removeConflictListener: vi.fn(),
  },
}));

vi.mock('./services/websocket', () => ({
  websocketService: {
    connect: vi.fn(async () => undefined),
    disconnect: vi.fn(),
    onMessage: vi.fn(),
    offMessage: vi.fn(),
  },
}));

vi.mock('react-toastify', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warn: vi.fn() },
  ToastContainer: () => <div data-testid="toast-container" />,
}));

describe('App 通知容器常驻', () => {
  it('任意视图下均挂载 toast 容器，防止提醒静默失效', async () => {
    cleanup();
    sessionStorage.clear(); safeStorage.clearAppSession();
    render(<App />);
    expect(await screen.findByTestId('toast-container')).toBeInTheDocument();
  });
});

describe('App 登录守卫', () => {
  beforeEach(() => {
    cleanup();
    sessionStorage.clear(); safeStorage.clearAppSession();
    vi.clearAllMocks();
  });

  it('未登录时渲染登录页而非任务列表', async () => {
    render(<App />);
    expect(await screen.findByRole('button', { name: /login/i })).toBeInTheDocument();
    expect(screen.queryByPlaceholderText('输入新任务...')).not.toBeInTheDocument();
  });

  it('冷启动无令牌且 refresh 探测被拒时停留在登录页（probe 模式）', async () => {
    const { apiService } = await import('./services/api');
    vi.mocked(apiService.refreshToken).mockRejectedValueOnce(new Error('401'));
    render(<App />);
    expect(await screen.findByRole('button', { name: /login/i })).toBeInTheDocument();
    expect(screen.queryByPlaceholderText('输入新任务...')).not.toBeInTheDocument();
    expect(vi.mocked(apiService.refreshToken)).toHaveBeenCalledWith(true);
  });

  it('持有访问令牌时直接进入任务主界面', async () => {
    safeStorage.set('access_token', 'token-abc');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /login/i })).not.toBeInTheDocument();
  });

  it('管理员邮箱持有令牌时主界面正常渲染并恢复管理态', async () => {
    const { apiService } = await import('./services/api');
    vi.mocked(apiService.getCurrentUser).mockResolvedValue({ id: 1, email: 'admin@e2e.local', role: 'admin' });
    safeStorage.set('access_token', 'admin-token');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();
    // 刷新/二次进入时也应恢复管理员标识（getCurrentUser 被调用）
    expect(vi.mocked(apiService.getCurrentUser)).toHaveBeenCalled();
  });

  it('已登录用户可添加任务', async () => {
    safeStorage.set('access_token', 'token-add');
    render(<App />);
    const input = await screen.findByPlaceholderText('输入新任务...');
    fireEvent.change(input, { target: { value: '新任务甲' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));

    const { indexedDBService } = await import('./services/indexedDB');
    const { syncManager } = await import('./services/syncManager');
    await waitFor(() => {
      expect(vi.mocked(indexedDBService.addTask)).toHaveBeenCalled();
    });
    expect(vi.mocked(syncManager.enqueueLocalChange)).toHaveBeenCalled();
  });

  it('已登录用户可完成任务与删除任务', async () => {
    const { apiService } = await import('./services/api');
    vi.mocked(apiService.getTasks).mockResolvedValue({
      tasks: [
        {
          id: 1,
          local_id: 'l1',
          title: '任务甲',
          description: '',
          status: 'todo',
          priority: 'medium',
          is_deleted: false,
          server_version: 1,
          created_at: '2026-01-01T00:00:00Z',
          updated_at: '2026-01-01T00:00:00Z',
        },
      ],
      pagination: { page: 1, pages: 1, total: 1 },
    } as never);
    safeStorage.set('access_token', 'token-ops');
    render(<App />);
    expect(await screen.findByText('任务甲')).toBeInTheDocument();

    // 点击状态文本完成任务
    fireEvent.click(screen.getByText('todo'));
    const { indexedDBService } = await import('./services/indexedDB');
    await waitFor(() => {
      expect(vi.mocked(indexedDBService.updateTask)).toHaveBeenCalled();
    });

    // 删除确认走 ConfirmDialog：点 Delete 后出现对话框，点"删除"才实际删除
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    fireEvent.click(await screen.findByRole('button', { name: '删除' }));
    await waitFor(() => {
      expect(vi.mocked(indexedDBService.deleteTask)).toHaveBeenCalled();
    });
  });

  it('服务端本页为空且有未同步增量时，保留本地回读避免白屏', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    // 服务端无任何任务，但本地有一条离线新建未上报
    vi.mocked(apiService.getTasks).mockResolvedValue({
      tasks: [],
      pagination: { page: 1, pages: 0, total: 0 },
    } as never);
    vi.mocked(indexedDBService.getTasksByUser).mockResolvedValue([
      {
        local_id: 'l-offline',
        server_id: 0,
        user_id: 'current-user',
        server_version: 0,
        title: '本地离线任务',
        description: '',
        status: 'todo',
        priority: 'medium',
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-01T00:00:00Z',
        is_deleted: false,
        last_modified: '2026-01-01T00:00:00Z',
      },
    ]);
    vi.mocked(indexedDBService.getPendingDeltas).mockResolvedValue([
      { id: 1, local_id: 'l-offline', op: 'insert', payload: { local_id: 'l-offline', title: '本地离线任务' }, client_version: 0, timestamp: 't' },
    ]);
    safeStorage.set('access_token', 'token-empty-page');
    render(<App />);

    // 本地回读渲染的任务不应被服务端空列表抹掉
    expect(await screen.findByText('本地离线任务')).toBeInTheDocument();
    // 恢复默认 mock，避免污染后续测试（clearAllMocks 不清 mockResolvedValue 实现）
    vi.mocked(indexedDBService.getPendingDeltas).mockResolvedValue([]);
    vi.mocked(indexedDBService.getTasksByUser).mockResolvedValue([]);
  });

  it('服务端本页为空且无未同步增量时，本地回读被清空', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    vi.mocked(apiService.getTasks).mockResolvedValue({
      tasks: [],
      pagination: { page: 1, pages: 0, total: 0 },
    } as never);
    vi.mocked(indexedDBService.getTasksByUser).mockResolvedValue([
      {
        local_id: 'l-stale',
        server_id: 0,
        user_id: 'current-user',
        server_version: 0,
        title: '陈旧本地任务',
        description: '',
        status: 'todo',
        priority: 'medium',
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-01T00:00:00Z',
        is_deleted: false,
        last_modified: '2026-01-01T00:00:00Z',
      },
    ]);
    vi.mocked(indexedDBService.getPendingDeltas).mockResolvedValue([]);
    safeStorage.set('access_token', 'token-empty-page-2');
    render(<App />);

    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.queryByText('陈旧本地任务')).not.toBeInTheDocument();
    });
    vi.mocked(indexedDBService.getPendingDeltas).mockResolvedValue([]);
    vi.mocked(indexedDBService.getTasksByUser).mockResolvedValue([]);
  });

  it('已登录用户登出后回到登录页', async () => {
    const { apiService } = await import('./services/api');
    // 真实 logout 会在 finally 中清除本地令牌，mock 同步该副作用
    vi.mocked(apiService.logout).mockImplementation(async () => {
      safeStorage.remove('access_token');
    });
    safeStorage.set('access_token', 'token-out');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '登出' }));

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /login/i })).toBeInTheDocument();
    });
    expect(vi.mocked(apiService.logout)).toHaveBeenCalled();
    expect(safeStorage.get('access_token')).toBeNull();
  });

  it('登出停止自动同步并关闭账号数据库，保留未同步数据', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    const { syncManager } = await import('./services/syncManager');
    vi.mocked(apiService.logout).mockImplementation(async () => {
      safeStorage.remove('access_token');
    });
    vi.mocked(syncManager.sync).mockRejectedValueOnce(new Error('flush failed'));
    safeStorage.set('access_token', 'token-out2');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '登出' }));

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /login/i })).toBeInTheDocument();
    });
    expect(vi.mocked(syncManager.stopAutoSync)).toHaveBeenCalled();
    expect(vi.mocked(indexedDBService.clearAllLocalData)).not.toHaveBeenCalled();
    expect(vi.mocked(indexedDBService.close)).toHaveBeenCalled();
  });

  it('登出后同一页面重新登录：恢复后台自动同步', async () => {
    const { apiService } = await import('./services/api');
    const { syncManager } = await import('./services/syncManager');
    vi.mocked(apiService.logout).mockImplementation(async () => {
      safeStorage.remove('access_token');
    });
    safeStorage.set('access_token', 'token-relogin');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();
    // 挂载时已启动一次后台同步
    expect(vi.mocked(syncManager.startAutoSync)).toHaveBeenCalledTimes(1);

    // 登出（无未同步增量，直接完成清理）
    fireEvent.click(screen.getByRole('button', { name: '登出' }));
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /login/i })).toBeInTheDocument();
    });
    expect(vi.mocked(syncManager.startAutoSync)).toHaveBeenCalledTimes(1);

    // 同页重新登录
    fireEvent.change(screen.getByPlaceholderText('Email'), { target: { value: 'user@test.local' } });
    fireEvent.change(screen.getByPlaceholderText('Password'), { target: { value: 'pw' } });
    fireEvent.click(screen.getByRole('button', { name: /login/i }));

    await waitFor(() => {
      expect(vi.mocked(syncManager.startAutoSync)).toHaveBeenCalledTimes(2);
    });
  });

  it('只在身份确认后打开对应账号数据库并启动同步', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    const { syncManager } = await import('./services/syncManager');
    let verify!: (user: { id: number; email: string }) => void;
    vi.mocked(apiService.getCurrentUser).mockImplementationOnce(() => new Promise(resolve => { verify = resolve; }));
    localStorage.setItem('user_email', 'previous@test.local');
    render(<App />);
    fireEvent.change(await screen.findByPlaceholderText('Email'), { target: { value: 'new@test.local' } });
    fireEvent.change(screen.getByPlaceholderText('Password'), { target: { value: 'pw' } });
    fireEvent.click(screen.getByRole('button', { name: /login/i }));
    await waitFor(() => expect(apiService.getCurrentUser).toHaveBeenCalled());
    expect(indexedDBService.init).not.toHaveBeenCalled();
    expect(syncManager.sync).not.toHaveBeenCalled();
    expect(apiService.getTasks).not.toHaveBeenCalled();
    verify({ id: 42, email: 'new@test.local' });
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();
    expect(indexedDBService.init).toHaveBeenCalledWith('account-42');
    expect(indexedDBService.clearAllLocalData).not.toHaveBeenCalled();
    expect(sessionStorage.getItem('user_email')).toBe('new@test.local');
  });

  it('身份验证失败不打开缓存、不启动同步并清除本标签令牌', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    const { syncManager } = await import('./services/syncManager');
    vi.mocked(apiService.getCurrentUser).mockRejectedValueOnce(new Error('offline'));
    safeStorage.set('access_token', 'unverified-token');
    render(<App />);
    expect(await screen.findByRole('button', { name: /login/i })).toBeInTheDocument();
    expect(indexedDBService.init).not.toHaveBeenCalled();
    expect(syncManager.startAutoSync).not.toHaveBeenCalled();
    expect(apiService.getTasks).not.toHaveBeenCalled();
    expect(safeStorage.get('access_token')).toBeNull();
  });
});

describe('App 批量删除 / 手动同步 / 编辑保存', () => {
  const twoTasks = {
    tasks: [
      { id: 1, local_id: 'lb1', title: '批量甲', description: '', status: 'todo', priority: 'medium', is_deleted: false, server_version: 1, created_at: 't0', updated_at: 't0' },
      { id: 2, local_id: 'lb2', title: '批量乙', description: '', status: 'todo', priority: 'medium', is_deleted: false, server_version: 1, created_at: 't0', updated_at: 't0' },
    ],
    pagination: { page: 1, pages: 1, total: 2 },
  };

  beforeEach(() => {
    cleanup();
    sessionStorage.clear(); safeStorage.clearAppSession();
    vi.clearAllMocks();
  });

  it('全选并确认批量删除：调用批量接口、展示撤销条，撤销恢复任务', async () => {
    const { apiService } = await import('./services/api');
    vi.mocked(apiService.getTasks).mockResolvedValue(twoTasks as never);
    safeStorage.set('access_token', 'token-batch');
    render(<App />);
    await screen.findByText('批量甲');

    // 页面上第一个复选框是批量操作栏的"全选"
    fireEvent.click(screen.getAllByRole('checkbox')[0]);
    fireEvent.click(screen.getByRole('button', { name: /批量删除/ }));
    fireEvent.click(await screen.findByRole('button', { name: '确定删除' }));

    await waitFor(() => expect(vi.mocked(apiService.batchDeleteTasks)).toHaveBeenCalled());
    const undoBtn = await screen.findByRole('button', { name: '撤销' });
    fireEvent.click(undoBtn);
    await waitFor(() => expect(vi.mocked(apiService.restoreTask)).toHaveBeenCalledWith(1));
    expect(vi.mocked(apiService.restoreTask)).toHaveBeenCalledWith(2);
  });

  it('批量删除失败时提示中文错误且不进入撤销态', async () => {
    const { apiService } = await import('./services/api');
    vi.mocked(apiService.getTasks).mockResolvedValue(twoTasks as never);
    vi.mocked(apiService.batchDeleteTasks).mockRejectedValueOnce(new Error('500'));
    safeStorage.set('access_token', 'token-batch-fail');
    render(<App />);
    await screen.findByText('批量甲');

    fireEvent.click(screen.getAllByRole('checkbox')[0]);
    fireEvent.click(screen.getByRole('button', { name: /批量删除/ }));
    fireEvent.click(await screen.findByRole('button', { name: '确定删除' }));

    const { toast } = await import('react-toastify');
    await waitFor(() => expect(vi.mocked(toast).error).toHaveBeenCalledWith('批量删除失败'));
    expect(screen.queryByRole('button', { name: '撤销' })).not.toBeInTheDocument();
  });

  it('手动同步成功不弹提示，失败弹出中文错误', async () => {
    const { apiService } = await import('./services/api');
    const { syncManager } = await import('./services/syncManager');
    vi.mocked(apiService.getTasks).mockResolvedValue(twoTasks as never);
    safeStorage.set('access_token', 'token-manual-sync');
    render(<App />);
    await screen.findByText('批量甲');

    vi.mocked(syncManager.sync).mockResolvedValueOnce(undefined);
    fireEvent.click(screen.getByRole('button', { name: '立即同步' }));
    await new Promise(r => setTimeout(r, 0));

    vi.mocked(syncManager.sync).mockRejectedValueOnce(new Error('offline'));
    fireEvent.click(screen.getByRole('button', { name: '立即同步' }));
    const { toast } = await import('react-toastify');
    await waitFor(() => expect(vi.mocked(toast).error).toHaveBeenCalledWith('同步失败，请重试'));
  });

  it('删除任务在确认框取消时不实际删除', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    vi.mocked(apiService.getTasks).mockResolvedValue({
      tasks: [twoTasks.tasks[0]],
      pagination: twoTasks.pagination,
    } as never);
    safeStorage.set('access_token', 'token-cancel-del');
    render(<App />);
    await screen.findByText('批量甲');

    // 点 Delete 仅打开确认对话框，此时尚未删除
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    const dialog = await screen.findByText('确定要删除任务"批量甲"吗？');
    expect(vi.mocked(indexedDBService.deleteTask)).not.toHaveBeenCalled();

    // 点"取消"关闭对话框，任务仍在
    fireEvent.click(screen.getByRole('button', { name: '取消' }));
    expect(screen.queryByText('确定要删除任务"批量甲"吗？')).not.toBeInTheDocument();
    expect(screen.getByText('批量甲')).toBeInTheDocument();
    expect(vi.mocked(indexedDBService.deleteTask)).not.toHaveBeenCalled();
  });

  it('编辑弹窗保存：todo→done 写入完成时间，再改回非完成时清除完成时间', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    vi.mocked(apiService.getTasks).mockResolvedValue({
      tasks: [twoTasks.tasks[0]],
      pagination: twoTasks.pagination,
    } as never);
    safeStorage.set('access_token', 'token-edit-save');
    render(<App />);
    await screen.findByText('批量甲');

    // 打开编辑弹窗（点击任务行触发 onEdit）
    fireEvent.click(screen.getByText('批量甲'));
    const saveBtn = await screen.findByRole('button', { name: '保存' });
    const statusSelect = Array.from(document.querySelectorAll('.task-edit-modal select'))[0];
    fireEvent.change(statusSelect, { target: { value: 'done' } });
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(vi.mocked(indexedDBService.updateTask)).toHaveBeenCalledWith(
        'lb1',
        expect.objectContaining({ status: 'done', completed_at: expect.any(String) }),
      );
    });

    // 再次打开：当前状态为 done，改回 todo 时应清除完成时间
    fireEvent.click(screen.getByText('批量甲'));
    const statusSelect2 = Array.from(document.querySelectorAll('.task-edit-modal select'))[0];
    fireEvent.change(statusSelect2, { target: { value: 'todo' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    await waitFor(() => {
      const calls = vi.mocked(indexedDBService.updateTask).mock.calls;
      const last = calls[calls.length - 1];
      expect(last[1]).toMatchObject({ status: 'todo' });
      expect((last[1] as unknown as Record<string, unknown>).completed_at).toBeUndefined();
    });
  });
});

describe('App 强制改密', () => {
  beforeEach(() => {
    cleanup();
    sessionStorage.clear(); safeStorage.clearAppSession();
    vi.clearAllMocks();
  });

  it('must_change_password 置位时改密弹层拦截主界面，成功后换新令牌恢复', async () => {
    const { apiService } = await import('./services/api');
    vi.mocked(apiService.getCurrentUser).mockResolvedValue({
      id: 1,
      email: 'user@test.local',
      must_change_password: true,
    });
    vi.mocked(apiService.changePassword).mockResolvedValue({
      access_token: 'tok-after-change',
      expires_in: 900,
      must_change_password: false,
    });
    safeStorage.set('access_token', 'old-pw-token');
    render(<App />);

    // 改密弹层优先渲染，主界面被拦截
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    expect(screen.queryByPlaceholderText('输入新任务...')).not.toBeInTheDocument();

    fireEvent.change(screen.getByPlaceholderText('当前密码'), { target: { value: 'old-1' } });
    fireEvent.change(screen.getByPlaceholderText('新密码'), { target: { value: 'NewPassw0rd!' } });
    fireEvent.change(screen.getByPlaceholderText('确认新密码'), { target: { value: 'NewPassw0rd!' } });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '修改密码' }));
    });

    // 改密成功：回主界面且会话使用新令牌
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(vi.mocked(apiService.changePassword)).toHaveBeenCalledWith('old-1', 'NewPassw0rd!');
  });

  it('改密失败停留在弹层（服务端 400 透出错误）', async () => {
    const { apiService } = await import('./services/api');
    vi.mocked(apiService.getCurrentUser).mockResolvedValue({
      id: 1,
      email: 'user@test.local',
      must_change_password: true,
    });
    vi.mocked(apiService.changePassword).mockRejectedValue({
      response: { status: 400, data: { error: '旧密码错误' } },
      message: 'Request failed',
    });
    safeStorage.set('access_token', 'old-pw-token');
    render(<App />);

    // 等待异步会话恢复完成、改密弹层出现后再操作
    expect(await screen.findByRole('dialog')).toBeInTheDocument();

    fireEvent.change(screen.getByPlaceholderText('当前密码'), { target: { value: 'wrong' } });
    fireEvent.change(screen.getByPlaceholderText('新密码'), { target: { value: 'NewPassw0rd!' } });
    fireEvent.change(screen.getByPlaceholderText('确认新密码'), { target: { value: 'NewPassw0rd!' } });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '修改密码' }));
    });

    expect(await screen.findByRole('alert')).toHaveTextContent('旧密码错误');
    expect(screen.queryByPlaceholderText('输入新任务...')).not.toBeInTheDocument();
  });
});
