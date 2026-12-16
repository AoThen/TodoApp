import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, cleanup, fireEvent, waitFor } from '@testing-library/react';
import App from './App';

vi.mock('./services/indexedDB', () => ({
  indexedDBService: {
    init: vi.fn(async () => undefined),
    getTaskByLocalId: vi.fn(async () => undefined),
    getTasksByUser: vi.fn(async () => []),
    getPendingDeltas: vi.fn(async () => []),
    clearDelta: vi.fn(async () => undefined),
    addTask: vi.fn(async () => undefined),
    updateTask: vi.fn(async () => undefined),
    deleteTask: vi.fn(async () => undefined),
    clearAllTasks: vi.fn(async () => undefined),
    clearAllDeltas: vi.fn(async () => undefined),
    clearAllConflicts: vi.fn(async () => undefined),
    clearDeltasByLocalIds: vi.fn(async () => undefined),
    clearDeltasByTask: vi.fn(async () => undefined),
    upsertTask: vi.fn(async () => undefined),
    clearAllLocalData: vi.fn(async () => undefined),
    hasLocalData: vi.fn(async () => false),
  },
}));

vi.mock('./services/api', () => ({
  apiService: {
    getTasks: vi.fn(async () => ({ tasks: [], pagination: { page: 1, pages: 1, total: 0 } })),
    getCurrentUser: vi.fn(async () => ({ email: 'user@test.local' })),
    login: vi.fn(async () => ({ access_token: 'tok-login' })),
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
    localStorage.clear();
    render(<App />);
    expect(await screen.findByTestId('toast-container')).toBeInTheDocument();
  });
});

describe('App 登录守卫', () => {
  beforeEach(() => {
    cleanup();
    localStorage.clear();
    vi.clearAllMocks();
  });

  it('未登录时渲染登录页而非任务列表', async () => {
    render(<App />);
    expect(await screen.findByRole('button', { name: /login/i })).toBeInTheDocument();
    expect(screen.queryByPlaceholderText('输入新任务...')).not.toBeInTheDocument();
  });

  it('持有访问令牌时直接进入任务主界面', async () => {
    localStorage.setItem('access_token', 'token-abc');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /login/i })).not.toBeInTheDocument();
  });

  it('管理员邮箱持有令牌时主界面正常渲染并恢复管理态', async () => {
    const { apiService } = await import('./services/api');
    vi.mocked(apiService.getCurrentUser).mockResolvedValue({ email: 'admin@e2e.local' } as never);
    localStorage.setItem('access_token', 'admin-token');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();
    // 刷新/二次进入时也应恢复管理员标识（getCurrentUser 被调用）
    expect(vi.mocked(apiService.getCurrentUser)).toHaveBeenCalled();
  });

  it('已登录用户可添加任务', async () => {
    localStorage.setItem('access_token', 'token-add');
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
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true);
    localStorage.setItem('access_token', 'token-ops');
    render(<App />);
    expect(await screen.findByText('任务甲')).toBeInTheDocument();

    // 点击状态文本完成任务
    fireEvent.click(screen.getByText('todo'));
    const { indexedDBService } = await import('./services/indexedDB');
    await waitFor(() => {
      expect(vi.mocked(indexedDBService.updateTask)).toHaveBeenCalled();
    });

    // 确认后删除任务
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    await waitFor(() => {
      expect(vi.mocked(indexedDBService.deleteTask)).toHaveBeenCalled();
    });
    expect(confirmSpy).toHaveBeenCalled();
    confirmSpy.mockRestore();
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
    localStorage.setItem('access_token', 'token-empty-page');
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
    localStorage.setItem('access_token', 'token-empty-page-2');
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
      localStorage.removeItem('access_token');
    });
    localStorage.setItem('access_token', 'token-out');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '登出' }));

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /login/i })).toBeInTheDocument();
    });
    expect(vi.mocked(apiService.logout)).toHaveBeenCalled();
    expect(localStorage.getItem('access_token')).toBeNull();
  });

  it('登出时先停止自动同步并清理本地数据，同步失败也不阻塞登出', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    const { syncManager } = await import('./services/syncManager');
    vi.mocked(apiService.logout).mockImplementation(async () => {
      localStorage.removeItem('access_token');
    });
    vi.mocked(syncManager.sync).mockRejectedValueOnce(new Error('flush failed'));
    localStorage.setItem('access_token', 'token-out2');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '登出' }));

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /login/i })).toBeInTheDocument();
    });
    expect(vi.mocked(syncManager.stopAutoSync)).toHaveBeenCalled();
    expect(vi.mocked(indexedDBService.clearAllLocalData)).toHaveBeenCalled();
  });

  it('登出前存在未同步增量且用户取消确认：保留本地数据并恢复自动同步', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    const { syncManager } = await import('./services/syncManager');
    vi.mocked(apiService.getCurrentUser).mockResolvedValue({ email: 'u@t.local' } as never);
    vi.mocked(apiService.logout).mockImplementation(async () => {
      localStorage.removeItem('access_token');
    });
    vi.mocked(indexedDBService.getPendingDeltas).mockResolvedValue([
      { id: 1, local_id: 'l-pending', op: 'update', payload: { title: 'x' }, timestamp: 0 } as never,
    ]);
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false);
    localStorage.setItem('access_token', 'token-out3');
    localStorage.setItem('user_email', 'u@t.local');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '登出' }));

    await waitFor(() => {
      // 挂载已调用 1 次；取消登出恢复自动同步为第 2 次
      expect(vi.mocked(syncManager.startAutoSync)).toHaveBeenCalledTimes(2);
    });
    expect(confirmSpy).toHaveBeenCalledWith(expect.stringContaining('尚未同步'));
    expect(vi.mocked(apiService.logout)).not.toHaveBeenCalled();
    expect(vi.mocked(indexedDBService.clearAllLocalData)).not.toHaveBeenCalled();
    expect(vi.mocked(syncManager.startAutoSync)).toHaveBeenCalledTimes(2);
    expect(localStorage.getItem('user_email')).toBe('u@t.local');
    confirmSpy.mockRestore();
    // 恢复默认 mock（clearAllMocks 不清 mockResolvedValue 实现），避免污染后续测试
    vi.mocked(indexedDBService.getPendingDeltas).mockImplementation(async () => []);
  });
  it('登出前存在未同步增量且用户确认：清理本地数据并移除归属标记', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    vi.mocked(apiService.logout).mockImplementation(async () => {
      localStorage.removeItem('access_token');
    });
    vi.mocked(indexedDBService.getPendingDeltas).mockResolvedValueOnce([
      { id: 1, local_id: 'l-pending', op: 'update', payload: { title: 'x' }, timestamp: 0 } as never,
    ]);
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true);
    localStorage.setItem('access_token', 'token-out4');
    localStorage.setItem('user_email', 'u2@t.local');
    render(<App />);
    expect(await screen.findByPlaceholderText('输入新任务...')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '登出' }));

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /login/i })).toBeInTheDocument();
    });
    expect(vi.mocked(indexedDBService.clearAllLocalData)).toHaveBeenCalled();
    expect(localStorage.getItem('user_email')).toBeNull();
    confirmSpy.mockRestore();
  });

  it('登出后同一页面重新登录：恢复后台自动同步', async () => {
    const { apiService } = await import('./services/api');
    const { syncManager } = await import('./services/syncManager');
    vi.mocked(apiService.logout).mockImplementation(async () => {
      localStorage.removeItem('access_token');
    });
    localStorage.setItem('access_token', 'token-relogin');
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

  it('切换到不同账号登录且本地有数据：确认后清理上一账号残留', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    vi.mocked(apiService.getCurrentUser).mockResolvedValue({ email: 'new@t.local' } as never);
    vi.mocked(indexedDBService.hasLocalData).mockResolvedValueOnce(true);
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true);
    localStorage.setItem('user_email', 'old@t.local');
    render(<App />);

    const emailInput = await screen.findByPlaceholderText('Email');
    const pwdInput = await screen.findByPlaceholderText('Password');
    fireEvent.change(emailInput, { target: { value: 'new@t.local' } });
    fireEvent.change(pwdInput, { target: { value: 'pw' } });
    fireEvent.click(screen.getByRole('button', { name: /login/i }));

    await waitFor(() => {
      expect(vi.mocked(indexedDBService.clearAllLocalData)).toHaveBeenCalled();
    });
    expect(confirmSpy).toHaveBeenCalledWith(expect.stringContaining('其他账号'));
    expect(localStorage.getItem('user_email')).toBe('new@t.local');
    confirmSpy.mockRestore();
  });

  it('同一账号重新登录：本地数据无缝保留，不触发清理', async () => {
    const { apiService } = await import('./services/api');
    const { indexedDBService } = await import('./services/indexedDB');
    vi.mocked(apiService.getCurrentUser).mockResolvedValue({ email: 'same@t.local' } as never);
    const confirmSpy = vi.spyOn(window, 'confirm');
    localStorage.setItem('user_email', 'same@t.local');
    render(<App />);

    await screen.findByRole('button', { name: /login/i });
    fireEvent.change(screen.getByPlaceholderText('Email'), { target: { value: 'same@t.local' } });
    fireEvent.change(screen.getByPlaceholderText('Password'), { target: { value: 'pw' } });
    fireEvent.click(screen.getByRole('button', { name: /login/i }));

    await waitFor(() => {
      expect(vi.mocked(apiService.getCurrentUser)).toHaveBeenCalled();
    });
    expect(confirmSpy).not.toHaveBeenCalled();
    expect(vi.mocked(indexedDBService.clearAllLocalData)).not.toHaveBeenCalled();
    expect(localStorage.getItem('user_email')).toBe('same@t.local');
    confirmSpy.mockRestore();
  });
});
