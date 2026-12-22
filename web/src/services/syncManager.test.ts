import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { safeStorage } from '../utils/safeStorage';
import { apiService } from './api';
import { indexedDBService } from './indexedDB';
import { ensureDeviceKey } from './deviceKey';
import { setAccountScope } from '../utils/accountScope';
import { syncManager } from './syncManager';

vi.mock('./api', () => ({
  apiService: { sync: vi.fn() },
}));

vi.mock('./deviceKey', () => ({
  ensureDeviceKey: vi.fn(async () => true),
}));

vi.mock('./indexedDB', () => ({
  indexedDBService: {
    takeSyncBatch: vi.fn(),
    getSyncMeta: vi.fn(),
    getTaskByServerId: vi.fn(),
    upsertTask: vi.fn(),
    updateTask: vi.fn(),
    clearDelta: vi.fn(),
    acknowledgeInsert: vi.fn(),
    addConflict: vi.fn(),
    updateSyncMeta: vi.fn(),
    enqueueDelta: vi.fn(),
    queueTaskMutation: vi.fn(),
  },
}));

const mockedSync = vi.mocked(apiService.sync);
const mockedDb = vi.mocked(indexedDBService);
const mockedEnsureDeviceKey = vi.mocked(ensureDeviceKey);

function makeDelta(id: number, localId: string) {
  return { id, local_id: localId, op: 'update' as const, payload: {}, client_version: 1, timestamp: new Date().toISOString() };
}

describe('syncManager', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    safeStorage.set('access_token', 'test-token');
    mockedSync.mockResolvedValue({ server_changes: [], client_changes: [], conflicts: [], last_cursor: 1 });
    mockedDb.takeSyncBatch.mockResolvedValue([]);
    mockedDb.getSyncMeta.mockResolvedValue(undefined);
    mockedDb.getTaskByServerId.mockResolvedValue(undefined);
  });

  afterEach(() => {
    syncManager.stopAutoSync();
    setAccountScope(null);
    safeStorage.remove('access_token');
  });

  it('无待同步增量时也调用服务端拉取其他设备变更', async () => {
    mockedDb.getSyncMeta.mockResolvedValue({ user_id: 'current-user', last_cursor: 12, last_server_version: 0 });
    await syncManager.sync();
    expect(mockedSync).toHaveBeenCalledWith(12, []);
  });

  it('空队列且无同步位点时以游标 0 拉取全量历史', async () => {
    await syncManager.sync();
    expect(mockedSync).toHaveBeenCalledWith(0, []);
  });

  it('未登录时即使有增量也不调用服务端（防登录页整页刷新循环）', async () => {
    safeStorage.remove('access_token');
    // 仅示意"存在待同步数据"；守卫在读取增量前即返回，真正的判别断言是下方不调用服务端
    mockedDb.takeSyncBatch.mockResolvedValue([makeDelta(1, 'l1')]);
    await syncManager.sync();
    expect(mockedSync).not.toHaveBeenCalled();
    expect(mockedDb.clearDelta).not.toHaveBeenCalled();
  });

  it('同步前确保设备密钥已配置（加密同步前置）', async () => {
    await syncManager.sync();
    expect(mockedEnsureDeviceKey).toHaveBeenCalledTimes(1);
    expect(mockedSync).toHaveBeenCalled();
  });

  it('设备密钥不可用（离线/存储失败）时仍继续同步，delta 保留待下轮重试', async () => {
    mockedEnsureDeviceKey.mockRejectedValueOnce(new Error('offline'));
    mockedDb.takeSyncBatch.mockResolvedValue([makeDelta(1, 'local-a')]);
    await expect(syncManager.sync()).resolves.toBeUndefined();
    expect(mockedEnsureDeviceKey).toHaveBeenCalledTimes(1);
    expect(mockedSync).toHaveBeenCalled();
  });

  it('正常同步：推送增量、清除已确认队列、更新同步位点', async () => {
    const d1 = makeDelta(1, 'local-a');
    const d2 = makeDelta(2, 'local-b');
    mockedDb.takeSyncBatch.mockResolvedValue([d1, d2]);
    mockedSync.mockResolvedValue({
      server_changes: [],
      client_changes: [
        { local_id: 'local-a', server_id: 11, op: 'update' },
        { local_id: 'local-b', server_id: 12, op: 'update' },
      ],
      conflicts: [],
      last_cursor: 20,
    });

    await syncManager.sync();

    expect(mockedSync).toHaveBeenCalledTimes(1);
    expect(mockedDb.clearDelta).toHaveBeenCalledWith(1);
    expect(mockedDb.clearDelta).toHaveBeenCalledWith(2);
    expect(mockedDb.updateSyncMeta).toHaveBeenCalledWith('current-user', {
      last_cursor: 20,
      last_server_version: 0,
    });
    expect(mockedDb.addConflict).not.toHaveBeenCalled();
  });

  it('服务端变更按 server_id 回写同步元数据并更新版本号', async () => {
    const d1 = makeDelta(1, 'local-a');
    mockedDb.takeSyncBatch.mockResolvedValue([d1]);
    mockedDb.getTaskByServerId.mockResolvedValue({ local_id: 'local-a', server_id: 99, server_version: 2, title: '旧' } as never);
    mockedSync.mockResolvedValue({
      server_changes: [{ id: 99, server_version: 3, title: '新标题', updated_at: '2026-01-02T01:00:00Z', is_deleted: false }],
      client_changes: [{ local_id: 'local-a', server_id: 99, op: 'update' }],
      conflicts: [],
      last_cursor: 21,
    });

    await syncManager.sync();

    expect(mockedDb.getTaskByServerId).toHaveBeenCalledWith(99);
    expect(mockedDb.updateTask).toHaveBeenCalledWith('local-a', expect.objectContaining({
      server_id: 99,
      server_version: 3,
      is_deleted: false,
    }));
  });

  it('server_changes 回写不覆盖本地内容字段（保留本地待同步编辑）', async () => {
    const d1 = makeDelta(1, 'local-a');
    mockedDb.takeSyncBatch.mockResolvedValue([d1]);
    mockedDb.getTaskByServerId.mockResolvedValue({ local_id: 'local-a', server_id: 99, server_version: 2, title: '本地待同步标题' } as never);
    mockedSync.mockResolvedValue({
      server_changes: [{ id: 99, server_version: 3, title: '服务端标题', updated_at: '2026-01-02T01:00:00Z', is_deleted: false }],
      client_changes: [{ local_id: 'local-a', server_id: 99, op: 'update' }],
      conflicts: [],
      last_cursor: 21,
    });

    await syncManager.sync();

    const writeback = mockedDb.updateTask.mock.calls.find(call => call[0] === 'local-a');
    expect(writeback).toBeTruthy();
    expect(writeback![1]).not.toHaveProperty('title');
  });

  it('冲突写入本地冲突表并通知监听者', async () => {
    const d1 = makeDelta(1, 'local-c');
    mockedDb.takeSyncBatch.mockResolvedValue([d1]);
    mockedSync.mockResolvedValue({
      server_changes: [],
      client_changes: [{ local_id: 'local-c', server_id: 7, op: 'update' }],
      conflicts: [{
        local_id: 'local-c', server_id: 7, reason: 'intelligent_merge',
        options: ['keep_server', 'keep_client', 'merge'],
        conflicts: [{ field_name: 'title', server_value: '服务端标题', client_value: '客户端标题' }],
      }],
      last_cursor: 22,
    });

    const listener = vi.fn();
    syncManager.onConflicts(listener);
    try {
      await syncManager.sync();
      expect(mockedDb.addConflict).toHaveBeenCalledWith(expect.objectContaining({
        local_id: 'local-c',
        server_id: 7,
        reason: 'intelligent_merge',
        options: ['keep_server', 'keep_client', 'merge'],
        conflicts: [{ field_name: 'title', server_value: '服务端标题', client_value: '客户端标题' }],
      }));
      expect(listener).toHaveBeenCalledTimes(1);
      expect(listener.mock.calls[0][0]).toHaveLength(1);
      expect(listener.mock.calls[0][0][0].local_id).toBe('local-c');
      expect(listener.mock.calls[0][0][0].conflicts).toEqual([
        { field_name: 'title', server_value: '服务端标题', client_value: '客户端标题' },
      ]);
    } finally {
      syncManager.removeConflictListener(listener);
    }
  });

  it('同步进行中重复调用会被跳过（防重入）', async () => {
    const d1 = makeDelta(1, 'local-a');
    mockedDb.takeSyncBatch.mockResolvedValue([d1]);

    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    let resolveSync!: (v: any) => void;
    mockedSync.mockImplementation(() => new Promise(resolve => { resolveSync = resolve; }));

    const first = syncManager.sync();
    const second = syncManager.sync(); // 此时 syncInProgress=true，应直接返回

    // 等待第一个 sync 走到 apiService.sync
    for (let i = 0; i < 10 && mockedSync.mock.calls.length === 0; i++) {
      await new Promise(r => setTimeout(r, 0));
    }
    expect(mockedSync).toHaveBeenCalledTimes(1);

    resolveSync({ server_changes: [], client_changes: [{ local_id: 'local-a', server_id: 1, op: 'update' }], conflicts: [], last_cursor: 1 });
    await Promise.all([first, second]);
    expect(mockedSync).toHaveBeenCalledTimes(1);
  });

  it('does not apply old receipts or cursor after an account change', async () => {
    setAccountScope('first', '1');
    mockedDb.takeSyncBatch.mockResolvedValue([makeDelta(1, 'old-change')]);
    let finish!: (response: Awaited<ReturnType<typeof apiService.sync>>) => void;
    mockedSync.mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }));
    const oldSync = syncManager.sync();
    await vi.waitFor(() => expect(mockedSync).toHaveBeenCalledTimes(1));
    setAccountScope('second', '2');
    finish({ server_changes: [], client_changes: [{ local_id: 'old-change', server_id: 1, op: 'update' }], conflicts: [], last_cursor: 123 });
    await oldSync;
    expect(mockedDb.clearDelta).not.toHaveBeenCalled();
    expect(mockedDb.updateSyncMeta).not.toHaveBeenCalled();
  });

  it('insert 回执把服务端 ID 与初始版本回写到本地任务', async () => {
    const insertDelta = {
      id: 1,
      local_id: 'delta-1',
      op: 'insert' as const,
      payload: { local_id: 'local-new', title: '新任务' },
      client_version: 1,
      timestamp: new Date().toISOString(),
    };
    mockedDb.takeSyncBatch.mockResolvedValue([insertDelta]);
    mockedSync.mockResolvedValue({
      server_changes: [],
      client_changes: [{ local_id: 'delta-1', server_id: 55, op: 'insert' }],
      conflicts: [],
      last_cursor: 30,
    });

    await syncManager.sync();

    expect(mockedDb.acknowledgeInsert).toHaveBeenCalledWith(insertDelta, 55, 1);
    expect(mockedDb.clearDelta).not.toHaveBeenCalled();
  });

  it('reconcileServerTasks 落库服务端任务，local_id 缺失时按 server_id 合成键，跳过已删除', async () => {
    await syncManager.reconcileServerTasks([
      { local_id: 's-1', server_id: 11, server_version: 2, title: 'S1' } as never,
      { local_id: '', server_id: 12, server_version: 1, title: 'S2' } as never,
      { local_id: 's-3', server_id: 13, is_deleted: true } as never,
    ]);

    expect(mockedDb.upsertTask).toHaveBeenCalledTimes(2);
    expect(mockedDb.upsertTask).toHaveBeenCalledWith(expect.objectContaining({
      local_id: 's-1',
      server_id: 11,
    }));
    expect(mockedDb.upsertTask).toHaveBeenCalledWith(expect.objectContaining({
      local_id: 'server-12',
      server_id: 12,
    }));
  });

  it('enqueueLocalChange 写入增量队列并触发 5 秒防抖同步', async () => {
    vi.useFakeTimers();
    try {
      mockedDb.takeSyncBatch.mockResolvedValue([makeDelta(1, 'insert-x')]);
      await syncManager.enqueueLocalChange('insert', { title: '新任务' }, 0);

      expect(mockedDb.enqueueDelta).toHaveBeenCalledTimes(1);
      expect(mockedDb.enqueueDelta).toHaveBeenCalledWith(expect.objectContaining({
        op: 'insert',
        client_version: 0,
      }));
      expect(mockedSync).not.toHaveBeenCalled();

      await vi.advanceTimersByTimeAsync(5000);
      expect(mockedSync).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it('startAutoSync 按周期自动同步，stopAutoSync 后停止', async () => {
    vi.useFakeTimers();
    try {
      mockedDb.takeSyncBatch.mockResolvedValue([makeDelta(1, 'local-a')]);

      syncManager.startAutoSync(1000);
      await vi.advanceTimersByTimeAsync(1000);
      expect(mockedSync).toHaveBeenCalledTimes(1);

      syncManager.stopAutoSync();
      await vi.advanceTimersByTimeAsync(5000);
      expect(mockedSync).toHaveBeenCalledTimes(1); // 不再增加
    } finally {
      vi.useRealTimers();
    }
  });

  it('同步失败时保留增量队列与同步位点，不清除任何数据', async () => {
    const d1 = makeDelta(1, 'local-a');
    mockedDb.takeSyncBatch.mockResolvedValue([d1]);
    mockedSync.mockRejectedValueOnce(new Error('network down'));

    await expect(syncManager.sync()).rejects.toThrow('network down');

    // 失败不得清除队列/回写位点，否则离线数据会丢
    expect(mockedDb.clearDelta).not.toHaveBeenCalled();
    expect(mockedDb.updateSyncMeta).not.toHaveBeenCalled();
    expect(mockedDb.updateTask).not.toHaveBeenCalled();
  });

  it('同步失败后队列仍在，恢复后可再次同步成功', async () => {
    const d1 = makeDelta(1, 'local-a');
    mockedDb.takeSyncBatch.mockResolvedValue([d1]);
    mockedSync.mockRejectedValueOnce(new Error('offline'));
    await expect(syncManager.sync()).rejects.toThrow('offline');

    mockedSync.mockResolvedValue({
      server_changes: [],
      client_changes: [{ local_id: 'local-a', server_id: 11, op: 'update' }],
      conflicts: [],
      last_cursor: 40,
    });
    await syncManager.sync();

    expect(mockedSync).toHaveBeenCalledTimes(2);
    expect(mockedDb.clearDelta).toHaveBeenCalledWith(1);
    expect(mockedDb.updateSyncMeta).toHaveBeenCalledWith('current-user', {
      last_cursor: 40,
      last_server_version: 0,
    });
  });

  it('stopAutoSync 清除尚未触发的防抖同步定时器', async () => {
    vi.useFakeTimers();
    try {
      mockedDb.takeSyncBatch.mockResolvedValue([makeDelta(1, 'local-pending')]);
      await syncManager.enqueueLocalChange('insert', { title: '待同步' }, 0);

      // 5 秒防抖窗口内主动停止，随后推进时间不应再触发同步
      syncManager.stopAutoSync();
      await vi.advanceTimersByTimeAsync(6000);
      expect(mockedSync).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it('reconcileServerTasks 单条落库失败不影响其余任务合并', async () => {
    mockedDb.upsertTask
      .mockRejectedValueOnce(new Error('db busy'))
      .mockResolvedValueOnce(undefined);
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {});

    await syncManager.reconcileServerTasks([
      { local_id: 's1', server_id: 21, title: '任务一', is_deleted: false },
      { local_id: 's2', server_id: 22, title: '任务二', is_deleted: false },
    ] as never);

    expect(mockedDb.upsertTask).toHaveBeenCalledTimes(2);
    expect(errSpy).toHaveBeenCalledTimes(1);
    errSpy.mockRestore();
  });

  it('enqueueTaskMutation 写入队列并合并防抖定时器（5 秒窗口内多次编辑只同步一次）', async () => {
    vi.useFakeTimers();
    try {
      const task = { local_id: 'lm1', server_id: 9, server_version: 2, title: 'x' } as never;
      await syncManager.enqueueTaskMutation(task, 'update', { status: 'done' });
      await syncManager.enqueueTaskMutation(task, 'update', { status: 'todo' });

      expect(mockedDb.queueTaskMutation).toHaveBeenCalledTimes(2);
      expect(mockedSync).not.toHaveBeenCalled();

      // 两次编辑共用同一防抖窗口，只有一个同步
      await vi.advanceTimersByTimeAsync(5000);
      expect(mockedSync).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it('积压超过 500 条时仅发送前 500 条，滞留 delta 保留待下轮（与服务端上限对齐）', async () => {
    const deltas = Array.from({ length: 600 }, (_, i) => makeDelta(i + 1, `bulk-${i}`));
    mockedDb.takeSyncBatch.mockResolvedValue(deltas as never);
    mockedSync.mockResolvedValue({
      server_changes: [],
      client_changes: deltas.slice(0, 500).map(d => ({ local_id: d.local_id, server_id: 1000, op: 'update' })),
      conflicts: [],
      last_cursor: 50,
    });

    await syncManager.sync();

    // 服务端只收到前 500 条
    expect(mockedSync).toHaveBeenCalledTimes(1);
    const sentChanges = mockedSync.mock.calls[0][1] as Array<{ id: number }>;
    expect(sentChanges).toHaveLength(500);
    // 仅本轮发出的 500 条回执被清理，后 100 条滞留队列
    expect(mockedDb.clearDelta).toHaveBeenCalledTimes(500);
    expect(mockedDb.clearDelta).toHaveBeenCalledWith(1);
    expect(mockedDb.clearDelta).not.toHaveBeenCalledWith(550);
  });

  it('分批同步中途失败：失败轮次不清理 delta 也不推游标，滞留部分下轮重发', async () => {
    const deltas = Array.from({ length: 600 }, (_, i) => makeDelta(i + 1, `bulk-${i}`));
    // 轮 1 拉取全部 600 条；轮 2（失败）真实队列中只剩未被清理的 100 条
    mockedDb.takeSyncBatch
      .mockResolvedValueOnce(deltas as never)
      .mockResolvedValueOnce(deltas.slice(500) as never);
    mockedSync
      .mockResolvedValueOnce({
        server_changes: [],
        client_changes: deltas.slice(0, 500).map(d => ({ local_id: d.local_id, server_id: 1000, op: 'update' })),
        conflicts: [],
        last_cursor: 50,
      })
      .mockRejectedValueOnce(new Error('网络中断'));

    await syncManager.sync();
    await expect(syncManager.sync()).rejects.toThrow('网络中断');

    // 轮 1 清理其回执 500 条；失败轮次 100 条全部保留（clearDelta 共 500 次）
    expect(mockedSync).toHaveBeenCalledTimes(2);
    const secondBatch = mockedSync.mock.calls[1][1] as Array<{ local_id: string }>;
    expect(secondBatch).toHaveLength(100);
    expect(secondBatch[0].local_id).toBe('bulk-500');
    expect(mockedDb.clearDelta).toHaveBeenCalledTimes(500);
    expect(mockedDb.clearDelta).not.toHaveBeenCalledWith(501);
    // 失败轮次不推进游标：updateSyncMeta 仅轮 1 成功时调用一次
    expect(mockedDb.updateSyncMeta).toHaveBeenCalledTimes(1);
    expect(mockedDb.updateSyncMeta).toHaveBeenCalledWith('current-user', { last_cursor: 50, last_server_version: 0 });
  });

  it('has_more 分批续拉：以 last_cursor 为游标续拉余量且不重发本地 delta', async () => {
    mockedSync
      .mockResolvedValueOnce({
        server_changes: [{ id: 1, server_version: 1, updated_at: '2026-01-01T00:00:00Z', is_deleted: false }],
        client_changes: [],
        conflicts: [],
        last_cursor: 50,
        has_more: true,
      })
      .mockResolvedValueOnce({
        server_changes: [{ id: 2, server_version: 1, updated_at: '2026-01-01T00:00:00Z', is_deleted: false }],
        client_changes: [],
        conflicts: [],
        last_cursor: 51,
        has_more: false,
      });

    await syncManager.sync();

    expect(mockedSync).toHaveBeenCalledTimes(2);
    expect(mockedSync).toHaveBeenNthCalledWith(1, 0, []);
    expect(mockedSync).toHaveBeenNthCalledWith(2, 50, []);
    expect(mockedDb.updateSyncMeta).toHaveBeenNthCalledWith(1, 'current-user', { last_cursor: 50, last_server_version: 0 });
    expect(mockedDb.updateSyncMeta).toHaveBeenNthCalledWith(2, 'current-user', { last_cursor: 51, last_server_version: 0 });
  });

  it('has_more 但游标不前进时停止续拉（防死循环）', async () => {
    mockedSync.mockResolvedValue({
      server_changes: [],
      client_changes: [],
      conflicts: [],
      last_cursor: 0,
      has_more: true,
    });

    await syncManager.sync();

    expect(mockedSync).toHaveBeenCalledTimes(1);
    expect(mockedDb.updateSyncMeta).toHaveBeenCalledTimes(1);
  });
});
