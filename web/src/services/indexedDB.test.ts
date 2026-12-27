import 'fake-indexeddb/auto';
import { describe, it, expect, beforeAll, beforeEach } from 'vitest';
import { indexedDBService, IndexedDBService } from './indexedDB';

let seq = 0;
function uniqueUser() {
  seq += 1;
  return `user-${seq}-${Math.random().toString(36).slice(2, 8)}`;
}

function makeTask(userId: string, title: string) {
  return {
    local_id: `${userId}-${title}-${Math.random().toString(36).slice(2, 8)}`,
    user_id: userId,
    server_version: 0,
    title,
    description: '',
    status: 'todo' as const,
    priority: 'medium' as const,
    is_deleted: false,
    last_modified: new Date().toISOString(),
  };
}

beforeAll(async () => {
  await indexedDBService.init();
});

describe('indexedDBService', () => {
  beforeEach(async () => {
    await indexedDBService.clearAllDeltas();
    await indexedDBService.clearAllConflicts();
  });

  it('addTask 自动补时间戳并可按 local_id/用户查询', async () => {
    const uid = uniqueUser();
    const task = await indexedDBService.addTask(makeTask(uid, '任务A'));

    expect(task.created_at).toBeTruthy();
    expect(task.updated_at).toBeTruthy();

    const byId = await indexedDBService.getTaskByLocalId(task.local_id);
    expect(byId?.title).toBe('任务A');

    const byUser = await indexedDBService.getTasksByUser(uid);
    expect(byUser).toHaveLength(1);

    const all = await indexedDBService.getAllTasks();
    expect(all.some(t => t.local_id === task.local_id)).toBe(true);
  });

  it('updateTask 合并字段并刷新 updated_at', async () => {
    const uid = uniqueUser();
    const task = await indexedDBService.addTask(makeTask(uid, '原标题'));
    await new Promise(r => setTimeout(r, 5));

    await indexedDBService.updateTask(task.local_id, { title: '新标题', status: 'done' });
    const updated = await indexedDBService.getTaskByLocalId(task.local_id);
    if (!updated) throw new Error('更新后的任务应存在');
    expect(updated.title).toBe('新标题');
    expect(updated.status).toBe('done');
    expect(updated.updated_at >= task.updated_at).toBe(true);
  });

  it('updateTask 不存在时抛错', async () => {
    await expect(indexedDBService.updateTask('ghost-id', { title: 'x' })).rejects.toThrow('Task not found');
  });

  it('upsertTask 新任务直接落库；已存在任务仅合并元数据不覆盖本地内容', async () => {
    const uid = uniqueUser();
    const local = await indexedDBService.addTask(makeTask(uid, '本地待同步标题'));
    await indexedDBService.updateTask(local.local_id, { server_id: 7, server_version: 1 });

    await indexedDBService.upsertTask({
      ...makeTask(uid, '服务端标题'),
      local_id: local.local_id,
      server_id: 7,
      server_version: 3,
    } as never);

    const merged = await indexedDBService.getTaskByLocalId(local.local_id);
    expect(merged?.title).toBe('本地待同步标题'); // 内容不被服务端列表回退
    expect(merged?.server_version).toBe(3);       // 元数据取最新
    expect(merged?.server_id).toBe(7);

    const foreign = makeTask(uid, '外来任务');
    await indexedDBService.upsertTask({ ...foreign, server_id: 99, server_version: 1 } as never);
    const fetched = await indexedDBService.getTaskByLocalId(foreign.local_id);
    expect(fetched?.server_id).toBe(99);
  });

  it('deleteTask 软删除：is_deleted 置真但数据保留', async () => {
    const uid = uniqueUser();
    const task = await indexedDBService.addTask(makeTask(uid, '待删除'));
    await indexedDBService.deleteTask(task.local_id);

    const all = await indexedDBService.getAllTasks();
    const found = all.find(t => t.local_id === task.local_id);
    expect(found?.is_deleted).toBe(true);
  });

  it('delta 队列：入队、读取、单条清除、全清', async () => {
    const id1 = await indexedDBService.enqueueDelta({ local_id: 'l1', op: 'insert', payload: { title: 'x' }, client_version: 0 });
    await indexedDBService.enqueueDelta({ local_id: 'l2', op: 'update', payload: {}, client_version: 1 });

    let pending = await indexedDBService.getPendingDeltas();
    expect(pending).toHaveLength(2);
    expect(pending[0].timestamp).toBeTruthy();

    await indexedDBService.clearDelta(id1);
    pending = await indexedDBService.getPendingDeltas();
    expect(pending).toHaveLength(1);
    expect(pending[0].local_id).toBe('l2');

    await indexedDBService.clearAllDeltas();
    expect(await indexedDBService.getPendingDeltas()).toHaveLength(0);
  });

  it('clearDeltasByTask 按 insert.local_id / update.server_id 双维度清理', async () => {
    // insert 增量的 payload.local_id 指向任务本地 ID
    await indexedDBService.enqueueDelta({
      local_id: 'q-insert-a', op: 'insert', payload: { local_id: 'task-a', title: 'A' }, client_version: 0,
    });
    // update 增量的 payload.id 指向服务端 ID
    await indexedDBService.enqueueDelta({
      local_id: 'q-update-b', op: 'update', payload: { id: 42, title: 'B2' }, client_version: 1,
    });
    await indexedDBService.enqueueDelta({
      local_id: 'q-update-c', op: 'update', payload: { id: 43, title: 'C' }, client_version: 1,
    });

    await indexedDBService.clearDeltasByTask({ localIds: ['task-a'], serverIds: [42] });

    const pending = await indexedDBService.getPendingDeltas();
    expect(pending).toHaveLength(1);
    expect(pending[0].local_id).toBe('q-update-c');

    await indexedDBService.clearAllDeltas();
  });

  it('clearDeltasByTask 空目标不动队列', async () => {
    await indexedDBService.enqueueDelta({ local_id: 'x-1', op: 'update', payload: { id: 7 }, client_version: 1 });
    await indexedDBService.clearDeltasByTask({});
    await indexedDBService.clearDeltasByTask({ localIds: [], serverIds: [] });
    expect(await indexedDBService.getPendingDeltas()).toHaveLength(1);
    await indexedDBService.clearAllDeltas();
  });

  it('clearDeltasByLocalIds 兼容旧调用：按 payload.local_id 清理 insert 增量', async () => {
    await indexedDBService.enqueueDelta({ local_id: 'q1', op: 'insert', payload: { local_id: 'a-1' }, client_version: 0 });
    await indexedDBService.enqueueDelta({ local_id: 'q2', op: 'insert', payload: { local_id: 'b-1' }, client_version: 0 });
    await indexedDBService.enqueueDelta({ local_id: 'q3', op: 'insert', payload: { local_id: 'c-1' }, client_version: 0 });

    await indexedDBService.clearDeltasByLocalIds(['a-1', 'c-1']);

    const pending = await indexedDBService.getPendingDeltas();
    expect(pending).toHaveLength(1);
    expect(pending[0].local_id).toBe('q2');

    await indexedDBService.clearAllDeltas();
  });

  it.each(['update', 'delete'] as const)('preserves an in-flight insert follow-up: %s', async (op) => {
    const task = await indexedDBService.addTask(makeTask(uniqueUser(), 'original'));
    await indexedDBService.enqueueDelta({
      local_id: 'stable-insert', op: 'insert', client_version: 0,
      payload: { local_id: task.local_id, title: 'original' },
    });
    const [sent] = await indexedDBService.takeSyncBatch();
    await indexedDBService.queueTaskMutation(task, op, { title: 'edited' });
    const [retry] = await indexedDBService.takeSyncBatch();
    expect(retry).toEqual(sent); // The first response may have been lost.
    await indexedDBService.acknowledgeInsert(sent, 55, 4);
    expect(await indexedDBService.getTaskByLocalId(task.local_id)).toMatchObject({ server_id: 55, server_version: 4 });
    expect(await indexedDBService.getPendingDeltas()).toMatchObject([
      { op, client_version: 4, payload: op === 'update' ? { id: 55, title: 'edited' } : { id: 55 } },
    ]);
    await indexedDBService.acknowledgeInsert(sent, 55, 4);
    expect(await indexedDBService.getPendingDeltas()).toHaveLength(1);
  });

  it('folds edits into an unsent insert and cancels it before upload', async () => {
    const task = await indexedDBService.addTask(makeTask(uniqueUser(), 'original'));
    await indexedDBService.enqueueDelta({
      local_id: 'unsent', op: 'insert', client_version: 0,
      payload: { local_id: task.local_id, title: 'original' },
    });
    await indexedDBService.queueTaskMutation(task, 'update', { title: 'edited' });
    expect(await indexedDBService.getPendingDeltas()).toMatchObject([{ payload: { title: 'edited' } }]);
    await indexedDBService.queueTaskMutation(task, 'delete', {});
    expect(await indexedDBService.getPendingDeltas()).toEqual([]);
  });

  it('uses the latest server id when the receipt is already committed', async () => {
    const task = await indexedDBService.addTask(makeTask(uniqueUser(), 'original'));
    await indexedDBService.enqueueDelta({
      local_id: 'already-confirmed', op: 'insert', client_version: 0,
      payload: { local_id: task.local_id, title: 'original' },
    });
    const [sent] = await indexedDBService.takeSyncBatch();
    await indexedDBService.acknowledgeInsert(sent, 55, 4);
    await indexedDBService.queueTaskMutation(task, 'update', { title: 'edited' });
    expect(await indexedDBService.getPendingDeltas()).toMatchObject([
      { op: 'update', client_version: 4, payload: { id: 55, title: 'edited' } },
    ]);
  });

  it('syncMeta 合并更新且保留未覆盖字段', async () => {
    await indexedDBService.updateSyncMeta('current-user', { last_cursor: 1, last_server_version: 5 });
    await indexedDBService.updateSyncMeta('current-user', { last_cursor: 2 });

    const meta = await indexedDBService.getSyncMeta('current-user');
    expect(meta?.last_cursor).toBe(2);
    expect(meta?.last_server_version).toBe(5); // 未覆盖字段保留
  });

  it('冲突：增查删清', async () => {
    await indexedDBService.addConflict({ local_id: 'c1', server_id: 1, reason: 'merge', options: ['keep_server'], created_at: 't' });
    await indexedDBService.addConflict({ local_id: 'c2', server_id: 2, reason: 'keep_server', options: [], created_at: 't' });

    let conflicts = await indexedDBService.getConflicts();
    expect(conflicts).toHaveLength(2);

    await indexedDBService.deleteConflict('c1');
    conflicts = await indexedDBService.getConflicts();
    expect(conflicts.map(c => c.local_id)).toEqual(['c2']);

    await indexedDBService.clearAllConflicts();
    expect(await indexedDBService.getConflicts()).toHaveLength(0);
  });

  it('冲突入队按 (local_id, server_id) 去重：同键重复入队就地更新而非新增', async () => {
    await indexedDBService.addConflict({ local_id: 'dup-1', server_id: 11, reason: 'version_conflict', options: ['a'], created_at: 't1' });
    const id = await indexedDBService.addConflict({ local_id: 'dup-1', server_id: 11, reason: 'version_conflict', options: ['b'], server_version: 9, created_at: 't2' });

    let list = await indexedDBService.getConflicts();
    expect(list).toHaveLength(1);
    expect(list[0].options).toEqual(['b']);
    expect(list[0].server_version).toBe(9);
    expect(list[0].id).toBe(id);

    // 不同 local_id 的同 server_id 冲突仍各自独立
    await indexedDBService.addConflict({ local_id: 'dup-2', server_id: 11, reason: 'version_conflict', options: ['c'], created_at: 't3' });
    list = await indexedDBService.getConflicts();
    expect(list).toHaveLength(2);

    await indexedDBService.clearAllConflicts();
  });

  it('getTaskByServerId 走索引点查', async () => {
    const uid = uniqueUser();
    const task = await indexedDBService.addTask(makeTask(uid, '索引查询'));
    await indexedDBService.updateTask(task.local_id, { server_id: 77 });

    expect((await indexedDBService.getTaskByServerId(77))?.local_id).toBe(task.local_id);
    expect(await indexedDBService.getTaskByServerId(0)).toBeUndefined();

    await indexedDBService.deleteTask(task.local_id);
  });

  it('getAllData 与 importData 往返', async () => {
    const uid = uniqueUser();
    const task = await indexedDBService.addTask(makeTask(uid, '备份任务'));
    await indexedDBService.updateSyncMeta('current-user', { last_cursor: 99, last_server_version: 9 });

    const backup = await indexedDBService.getAllData();
    expect(backup.tasks.some(t => t.local_id === task.local_id)).toBe(true);

    await indexedDBService.importData({ tasks: backup.tasks, deltas: backup.deltas, meta: backup.meta });
    const restored = await indexedDBService.getSyncMeta('current-user');
    expect(restored?.last_server_version).toBe(9);
  });

  it('hasLocalData：有任务/增量/sync_meta 均判定为有，全空判定为无', async () => {
    const uid = uniqueUser();
    // 清场：前序用例可能残留任务/同步元数据
    await indexedDBService.clearAllLocalData();
    expect(await indexedDBService.hasLocalData()).toBe(false);

    await indexedDBService.updateSyncMeta('current-user', { last_server_version: 1 });
    expect(await indexedDBService.hasLocalData()).toBe(true);
    await indexedDBService.clearAllLocalData();
    expect(await indexedDBService.hasLocalData()).toBe(false);

    const task = await indexedDBService.addTask(makeTask(uid, '数据A'));
    expect(await indexedDBService.hasLocalData()).toBe(true);
    await indexedDBService.deleteTask(task.local_id);
    await indexedDBService.clearAllTasks();
    expect((await indexedDBService.getTasksByUser(uid))).toHaveLength(0);

    await indexedDBService.enqueueDelta({ local_id: 'd-1', op: 'update', payload: { status: 'done' }, client_version: 0 });
    expect(await indexedDBService.hasLocalData()).toBe(true);
    await indexedDBService.clearAllLocalData();
    expect(await indexedDBService.getPendingDeltas()).toHaveLength(0);
    expect(await indexedDBService.hasLocalData()).toBe(false);
  });

  it('clearAllLocalData 一次清空任务/增量/冲突/同步元数据', async () => {
    const uid = uniqueUser();
    await indexedDBService.addTask(makeTask(uid, '清A'));
    await indexedDBService.enqueueDelta({ local_id: 'd-2', op: 'update', payload: { status: 'todo' }, client_version: 0 });
    await indexedDBService.addConflict({ local_id: 'd-2', server_id: 7, reason: 'x', options: ['a'], created_at: 't' });
    await indexedDBService.updateSyncMeta('current-user', { last_server_version: 42 });

    await indexedDBService.clearAllLocalData();

    expect((await indexedDBService.getTasksByUser(uid))).toHaveLength(0);
    expect(await indexedDBService.getPendingDeltas()).toHaveLength(0);
    expect(await indexedDBService.getConflicts()).toHaveLength(0);
    expect(await indexedDBService.getSyncMeta('current-user')).toBeUndefined();
  });
});

describe('categories 分类本地缓存', () => {
  it('saveCategories 全量回写并按 sort_order 读取', async () => {
    await indexedDBService.saveCategories([
      { id: 3, name: '其他', color: '#f59e0b', sort_order: 2 },
      { id: 1, name: '工作', color: '#3b82f6', sort_order: 0 },
      { id: 2, name: '生活', color: '#10b981', sort_order: 1 },
    ]);
    expect((await indexedDBService.getCategories()).map(c => c.name)).toEqual(['工作', '生活', '其他']);

    // 全量覆盖：旧分类被清掉
    await indexedDBService.saveCategories([{ id: 9, name: '新分类', color: '#111111', sort_order: 0 }]);
    expect((await indexedDBService.getCategories()).map(c => c.id)).toEqual([9]);
  });

  it('zeroTasksInCategory 仅归零指定分类的任务', async () => {
    const uid = uniqueUser();
    const inCat = await indexedDBService.addTask(makeTask(uid, '在分类任务'));
    const plain = await indexedDBService.addTask(makeTask(uid, '未分类任务'));
    await indexedDBService.updateTask(inCat.local_id, { category_id: 9 });

    const n = await indexedDBService.zeroTasksInCategory(9);
    expect(n).toBe(1);
    expect((await indexedDBService.getTaskByLocalId(inCat.local_id))?.category_id).toBe(0);
    expect((await indexedDBService.getTaskByLocalId(plain.local_id))?.category_id).toBeUndefined();

    // 未知/零分类无副作用
    expect(await indexedDBService.zeroTasksInCategory(0)).toBe(0);
    await indexedDBService.deleteTask(inCat.local_id);
    await indexedDBService.deleteTask(plain.local_id);
  });

  it('clearAllLocalData 连分类缓存一并清空', async () => {
    await indexedDBService.saveCategories([{ id: 1, name: '工作', color: '#000000', sort_order: 0 }]);
    expect((await indexedDBService.getCategories()).length).toBe(1);
    await indexedDBService.clearAllLocalData();
    expect(await indexedDBService.getCategories()).toHaveLength(0);
  });
});

it('isolates task data, queue and cursor by server/account and preserves the legacy store', async () => {
  const db = new IndexedDBService();
  const legacy = makeTask('legacy', 'unverified origin');
  try {
    await db.init();
    await db.addTask(legacy);
    await db.init('server-a:1');
    expect(await db.getAllTasks()).toEqual([]);
    const task = await db.addTask(makeTask('current-user', 'owner one'));
    await db.enqueueDelta({ local_id: 'private', op: 'insert', client_version: 0, payload: { local_id: task.local_id } });
    await db.updateSyncMeta('current-user', { last_cursor: 23, last_server_version: 0 });
    for (const scope of ['server-a:2', 'server-b:1']) {
      await db.init(scope);
      expect(await db.getAllTasks()).toEqual([]);
      expect(await db.getPendingDeltas()).toEqual([]);
      expect(await db.getSyncMeta('current-user')).toBeUndefined();
    }
    await db.init('server-a:1');
    expect(await db.getTaskByLocalId(task.local_id)).toBeDefined();
    expect(await db.getPendingDeltas()).toHaveLength(1);
    expect(await db.getSyncMeta('current-user')).toMatchObject({ last_cursor: 23 });
    await db.init();
    expect(await db.getTaskByLocalId(legacy.local_id)).toBeDefined();
  } finally {
    db.close();
  }
});
