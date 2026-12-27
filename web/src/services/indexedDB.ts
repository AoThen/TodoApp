import { openDB, DBSchema, IDBPDatabase } from 'idb';
import { makeUniqueId } from '../utils/uniqueId';

interface Task {
  local_id: string;
  server_id?: number;
  user_id: string;
  server_version: number;
  title: string;
  description: string;
  status: 'todo' | 'in_progress' | 'done' | 'archived';
  priority: 'low' | 'medium' | 'high';
  due_at?: string;
  created_at: string;
  updated_at: string;
  completed_at?: string;
  is_deleted: boolean;
  last_modified: string;
  /** 手动排序值：越小越靠前；缺省 0（回退创建时间序） */
  sort_order?: number;
  /** 循环规则：'' / daily / weekly / monthly / weekdays */
  recurrence_type?: string;
  /** 循环系列 ID：同一系列的任务共享，服务端据此生成下一次 */
  recurrence_series_id?: string;
  /** 任务分类 ID（0/缺省 = 未分类）；已删除的分类在渲染时兜底显示为未分类 */
  category_id?: number;
}

/** 用户自定义分类（服务端 /categories 下发，本地缓存供离线选择与徽章渲染） */
export interface Category {
  id: number;
  name: string;
  color: string;
  sort_order: number;
}

interface DeltaChange {
  id?: number;
  local_id: string;
  op: 'insert' | 'update' | 'delete';
  payload: Record<string, unknown>;
  client_version: number;
  timestamp: string;
  // Once an insert may have reached the server, never change its wire payload.
  sent?: boolean;
  follow_up?: { op: 'update' | 'delete'; payload: Record<string, unknown> };
}

interface SyncMeta {
  user_id: string;
  /** 服务端变更序列水位（per-user 单调递增），下一轮同步原样回传；0 = 尚无基线 */
  last_cursor?: number;
  last_server_version: number;
}

interface Conflict {
  id?: number;
  local_id: string;
  server_id: number;
  reason: string;
  options: string[];
  /** 字段级冲突明细（服务端智能合并时下发） */
  conflicts?: Array<{
    field_name: string;
    server_value: unknown;
    client_value: unknown;
  }>;
  /** 冲突发生时服务器端任务版本号，用于"保留本地"时作为 CV 重放 */
  server_version?: number;
  created_at: string;
}

interface TodoAppDB extends DBSchema {
  tasks: {
    key: string;
    value: Task;
    indexes: {
      'by-user-id': string;
      'by-status': string;
      'by-due-at': string;
      'by-last-modified': string;
      'by-server-id': number;
    };
  };
  delta_queue: {
    key: number;
    value: DeltaChange;
    indexes: {
      'by-timestamp': string;
    };
  };
  sync_meta: {
    key: string;
    value: SyncMeta;
  };
  conflicts: {
    key: number;
    value: Conflict;
  };
  // 分类本地缓存（按账号隔离的库内仅存当前用户分类；服务端 /categories 全量刷新）
  categories: {
    key: number;
    value: Category;
  };
}

const DB_NAME = 'todoapp-db';
// 前端库内部版本：v2 为 tasks 增加 by-server-id 索引；v3 增加 categories 缓存 store
// （既有库升级时幂等补建，见 upgrade 回调）
const DB_VERSION = 3;

export class IndexedDBService {
  private db: IDBPDatabase<TodoAppDB> | null = null;

  private name: string | null = null;
  private openRevision = 0;

  close(): void {
    this.openRevision++;
    this.db?.close();
    this.db = null;
    this.name = null;
  }

  async init(scope?: string): Promise<void> {
    const name = scope === undefined ? DB_NAME : `${DB_NAME}:account:${scope}`;
    if (this.db && name === this.name) return;
    this.close();
    const revision = this.openRevision;
    const db = await openDB<TodoAppDB>(name, DB_VERSION, {
      upgrade(db, _oldVersion, _newVersion, transaction) {
        // Tasks store
        if (!db.objectStoreNames.contains('tasks')) {
          const taskStore = db.createObjectStore('tasks', { keyPath: 'local_id' });
          taskStore.createIndex('by-user-id', 'user_id');
          taskStore.createIndex('by-status', 'status');
          taskStore.createIndex('by-due-at', 'due_at');
          taskStore.createIndex('by-last-modified', 'last_modified');
          taskStore.createIndex('by-server-id', 'server_id');
        } else {
          // 既有库升级：幂等补建索引（索引已存在时跳过）
          // 升级期间须用回调提供的 versionchange 事务取 store（新开事务会被浏览器拒绝）
          const taskStore = transaction.objectStore('tasks');
          if (!taskStore.indexNames.contains('by-server-id')) {
            taskStore.createIndex('by-server-id', 'server_id');
          }
        }

        // Delta queue store
        if (!db.objectStoreNames.contains('delta_queue')) {
          const deltaStore = db.createObjectStore('delta_queue', { keyPath: 'id', autoIncrement: true });
          deltaStore.createIndex('by-timestamp', 'timestamp');
        }

        // Sync meta store
        if (!db.objectStoreNames.contains('sync_meta')) {
          db.createObjectStore('sync_meta', { keyPath: 'user_id' });
        }

        // Conflicts store
        if (!db.objectStoreNames.contains('conflicts')) {
          db.createObjectStore('conflicts', { keyPath: 'id', autoIncrement: true });
        }

        // Categories store（v3 新增；幂等补建）
        if (!db.objectStoreNames.contains('categories')) {
          db.createObjectStore('categories', { keyPath: 'id' });
        }
      },
    });
    if (revision !== this.openRevision) {
      db.close();
      throw new Error('本地数据库所属会话已变更');
    }
    this.db = db;
    this.name = name;
  }

  // Task operations
  async addTask(task: Omit<Task, 'created_at' | 'updated_at'>): Promise<Task> {
    const now = new Date().toISOString();
    const newTask: Task = {
      ...task,
      created_at: now,
      updated_at: now,
    };
    await this.db!.put('tasks', newTask);
    return newTask;
  }

  async updateTask(localId: string, updates: Partial<Task>): Promise<void> {
    const tx = this.db!.transaction('tasks', 'readwrite');
    const task = await tx.store.get(localId);
    if (!task) throw new Error('Task not found');

    const updatedTask: Task = {
      ...task,
      ...updates,
      // 调用方显式携带 updated_at（如服务端时间戳回写）时优先采用，避免被本地时间覆盖
      updated_at: updates.updated_at ?? new Date().toISOString(),
    };
    await tx.store.put(updatedTask);
    await tx.done;
  }

  /**
   * 服务端任务落库（不存在则新建）。
   * 本地已有记录时仅合并同步元数据并补齐缺失字段，内容以本地为准——
   * 本地可能带有尚未同步的编辑，服务端列表刷新不得回退这些改动
   * （与 sync() 中 server_changes 只回写元数据的策略一致）。
   */
  async upsertTask(task: Task): Promise<void> {
    const tx = this.db!.transaction('tasks', 'readwrite');
    const existing = await tx.store.get(task.local_id);
    const merged: Task = existing ? {
      ...task,
      ...existing,
      server_id: existing.server_id ?? task.server_id,
      server_version: Math.max(existing.server_version ?? 0, task.server_version ?? 0),
    } : task;
    await tx.store.put(merged);
    await tx.done;
  }

  async deleteTask(localId: string): Promise<void> {
    await this.updateTask(localId, { is_deleted: true });
  }

  async getTasksByUser(userId: string): Promise<Task[]> {
    return this.db!.getAllFromIndex('tasks', 'by-user-id', userId);
  }

  async getTaskByLocalId(localId: string): Promise<Task | undefined> {
    return this.db!.get('tasks', localId);
  }

  async getTaskByServerId(serverId: number): Promise<Task | undefined> {
    // 走 by-server-id 索引点查，替代全表扫描（server_id 为 0/负数无匹配任务）
    if (serverId <= 0) return undefined;
    return this.db!.getFromIndex('tasks', 'by-server-id', serverId);
  }

  async getAllTasks(): Promise<Task[]> {
    return this.db!.getAll('tasks');
  }

  // Delta queue operations
  async enqueueDelta(change: Omit<DeltaChange, 'id' | 'timestamp'>): Promise<number> {
    const delta: DeltaChange = {
      ...change,
      timestamp: new Date().toISOString(),
    };
    return this.db!.add('delta_queue', delta);
  }

  async getPendingDeltas(): Promise<DeltaChange[]> {
    return this.db!.getAll('delta_queue');
  }

  async clearDelta(id: number): Promise<void> {
    await this.db!.delete('delta_queue', id);
  }

  /** Capture outbound deltas and persist the insert fence before making any network request. */
  async takeSyncBatch(): Promise<DeltaChange[]> {
    const tx = this.db!.transaction('delta_queue', 'readwrite');
    const rows = await tx.store.getAll();
    for (const row of rows) {
      if (row.op === 'insert' && !row.sent) await tx.store.put({ ...row, sent: true });
    }
    await tx.done;
    // Queue bookkeeping is local, not part of the wire protocol.
    return rows.map(({ sent, follow_up, ...delta }) => delta);
  }

  /** Decide using the latest local task and queue in the same transaction as the write. */
  async queueTaskMutation(task: Task, op: 'update' | 'delete', payload: Record<string, unknown>): Promise<void> {
    const tx = this.db!.transaction(['tasks', 'delta_queue'], 'readwrite');
    const fresh = await tx.objectStore('tasks').get(task.local_id);
    const queue = tx.objectStore('delta_queue');
    const serverId = fresh?.server_id ?? task.server_id;
    if (serverId) {
      await queue.add({
        op, local_id: makeUniqueId(op), payload: { ...payload, id: serverId },
        client_version: fresh?.server_version ?? task.server_version, timestamp: new Date().toISOString(),
      });
    } else {
      const insert = (await queue.getAll()).find(d => d.op === 'insert' && d.payload.local_id === task.local_id);
      if (insert?.id != null) {
        if (insert.sent) {
          const followUp = insert.follow_up;
          if (followUp?.op !== 'delete') {
            await queue.put({ ...insert, follow_up: { op, payload: op === 'delete' ? {} : { ...followUp?.payload, ...payload } } });
          }
        } else if (op === 'delete') {
          await queue.delete(insert.id);
        } else {
          await queue.put({ ...insert, payload: { ...insert.payload, ...payload } });
        }
      }
    }
    await tx.done;
  }

  /** Apply an insert receipt and preserve edits made after the original insert was sent. */
  async acknowledgeInsert(sent: DeltaChange, serverId: number, version: number): Promise<void> {
    if (sent.id == null) return;
    const tx = this.db!.transaction(['tasks', 'delta_queue'], 'readwrite');
    const queue = tx.objectStore('delta_queue');
    const current = await queue.get(sent.id);
    if (current?.op === 'insert' && current.local_id === sent.local_id) {
      const tasks = tx.objectStore('tasks');
      const localId = current.payload.local_id;
      const task = typeof localId === 'string' ? await tasks.get(localId) : undefined;
      const followUp = current.follow_up;
      if (serverId > 0) {
        const serverVersion = Math.max(version, task?.server_version ?? 0);
        if (task) await tasks.put({ ...task, server_id: serverId, server_version: serverVersion });
        if (followUp) {
          await queue.add({
            op: followUp.op, local_id: makeUniqueId(followUp.op), payload: { ...followUp.payload, id: serverId },
            client_version: serverVersion, timestamp: new Date().toISOString(),
          });
        }
      } else if (followUp?.op === 'update') {
        // The original insert was rejected; retry with the corrected fields.
        await queue.add({
          op: 'insert', local_id: current.local_id, payload: { ...current.payload, ...followUp.payload },
          client_version: current.client_version, timestamp: new Date().toISOString(),
        });
      }
      await queue.delete(sent.id);
    }
    await tx.done;
  }

  async clearAllDeltas(): Promise<void> {
    await this.db!.clear('delta_queue');
  }

/**
   * 清理队列中属于指定任务的待同步增量（如已通过服务端直接删除的任务），
   * 避免残留增量在下次同步时与已删除任务冲突。
   *
   * 匹配语义：
   * - insert 增量：payload.local_id 等于任务 local_id
   * - update/delete 增量：payload.id 等于任务 server_id
   * 调用方传入 { localIds?, serverIds? } 中的任一维度即可；
   * delta 自身的 local_id 是队列 ID，与任务 local_id 不同命名空间，不参与匹配。
   */
  async clearDeltasByTask(targets: { localIds?: string[]; serverIds?: number[] }): Promise<void> {
    const localSet = new Set(targets.localIds ?? []);
    const serverSet = new Set(targets.serverIds ?? []);
    if (localSet.size === 0 && serverSet.size === 0) return;

    const pending = await this.db!.getAll('delta_queue');
    const toDelete = pending.filter(d => {
      if (d.op === 'insert') {
        return typeof d.payload?.local_id === 'string' && localSet.has(d.payload.local_id as string);
      }
      return typeof d.payload?.id === 'number' && serverSet.has(d.payload.id as number);
    });
    await Promise.all(
      toDelete.flatMap(d => d.id != null ? [this.db!.delete('delta_queue', d.id)] : [])
    );
  }

  /** 兼容旧调用方：仅按任务 local_id 清理（匹配 insert 增量） */
  async clearDeltasByLocalIds(localIds: string[]): Promise<void> {
    await this.clearDeltasByTask({ localIds });
  }

  // 清空本地全部任务(登出时使用,避免下一个账号看到上一账号残留数据)
  async clearAllTasks(): Promise<void> {
    await this.db!.clear('tasks');
  }

  // Sync meta operations
  async getSyncMeta(userId: string): Promise<SyncMeta | undefined> {
    return this.db!.get('sync_meta', userId);
  }

  async updateSyncMeta(userId: string, meta: Partial<SyncMeta>): Promise<void> {
    const existing = await this.getSyncMeta(userId);
    const mergedMeta: SyncMeta = {
      user_id: userId,
      last_server_version: 0,
      ...existing,
      ...meta,
    };
    await this.db!.put('sync_meta', mergedMeta);
  }

  // Conflict operations
  /**
   * 入冲突队列：同一 (local_id, server_id) 的冲突就地更新而非新增。
   * version_conflict 的 delta 会滞留逐轮重放，不去重时每轮同步都会新增一条记录，
   * 导致 IndexedDB 冲突表无界增长且 resolve 按 local_id 匹配产生歧义。
   */
  async addConflict(conflict: Omit<Conflict, 'id'>): Promise<number> {
    const tx = this.db!.transaction('conflicts', 'readwrite');
    const existing = await tx.store.getAll();
    const dup = existing.find(c => c.local_id === conflict.local_id && c.server_id === conflict.server_id);
    let id: number;
    if (dup && dup.id != null) {
      await tx.store.put({
        ...dup,
        reason: conflict.reason,
        options: conflict.options,
        conflicts: conflict.conflicts,
        server_version: conflict.server_version,
        created_at: conflict.created_at,
      });
      id = dup.id;
    } else {
      id = await tx.store.add(conflict);
    }
    await tx.done;
    return id;
  }

  async getConflicts(): Promise<Conflict[]> {
    return this.db!.getAll('conflicts');
  }

  async deleteConflict(localId: string): Promise<void> {
    const conflicts = await this.getConflicts();
    const conflict = conflicts.find(c => c.local_id === localId);
    if (conflict && conflict.id) {
      await this.db!.delete('conflicts', conflict.id);
    }
  }

  async clearConflict(id: number): Promise<void> {
    await this.db!.delete('conflicts', id);
  }

  async clearAllConflicts(): Promise<void> {
    await this.db!.clear('conflicts');
  }

  // ========== 分类本地缓存（服务端全量刷新；离线时表单选择与徽章渲染沿用旧缓存） ==========

  async getCategories(): Promise<Category[]> {
    const list = await this.db!.getAll('categories');
    return list.sort((a, b) => a.sort_order - b.sort_order || a.id - b.id);
  }

  /** 服务端分类列表全量回写本地缓存（登录/每轮同步前拉取，失败不阻断同步） */
  async saveCategories(list: Category[]): Promise<void> {
    const tx = this.db!.transaction('categories', 'readwrite');
    await tx.store.clear();
    for (const c of list) {
      await tx.store.put(c);
    }
    await tx.done;
  }

  /** 删除分类后本地任务即时归"未分类"（与服务端归零一致，避免离线期间悬空徽章） */
  async zeroTasksInCategory(categoryId: number): Promise<number> {
    if (categoryId <= 0 || !this.db) return 0;
    const tasks = await this.getAllTasks();
    const tx = this.db!.transaction('tasks', 'readwrite');
    let count = 0;
    for (const task of tasks) {
      if (task.category_id === categoryId) {
        await tx.store.put({ ...task, category_id: 0 });
        count++;
      }
    }
    await tx.done;
    return count;
  }

  // 一次性清空全部本地数据（任务/增量/冲突/同步元数据/分类缓存），主动登出与账号切换确认后使用，
  // 避免多账号切换时残留上一账号的离线数据被推入新账号
  async clearAllLocalData(): Promise<void> {
    if (!this.db) return;
    await Promise.all([
      this.db!.clear('tasks'),
      this.db!.clear('delta_queue'),
      this.db!.clear('conflicts'),
      this.db!.clear('sync_meta'),
      this.db!.clear('categories'),
    ]);
  }

  // 本地是否存在数据（账号切换检测：强制登出后残留数据归属上一账号）
  async hasLocalData(): Promise<boolean> {
    if (!this.db) return false;
    const [tasks, deltas] = await Promise.all([
      this.db!.count('tasks'),
      this.db!.count('delta_queue'),
    ]);
    if (tasks > 0 || deltas > 0) return true;
    return (await this.getSyncMeta('current-user')) !== undefined;
  }

  // Utility operations
  async getAllData(): Promise<{
    tasks: Task[];
    deltas: DeltaChange[];
    meta: SyncMeta | undefined;
    conflicts: Conflict[];
  }> {
    return {
      tasks: await this.getAllTasks(),
      deltas: await this.getPendingDeltas(),
      meta: await this.db!.get('sync_meta', 'current-user'),
      conflicts: await this.getConflicts(),
    };
  }

  async importData(data: {
    tasks: Task[];
    deltas?: DeltaChange[];
    meta?: SyncMeta;
  }): Promise<void> {
    const tx = this.db!.transaction(['tasks', 'delta_queue', 'sync_meta'], 'readwrite');
    await Promise.all([
      ...data.tasks.map(task => tx.objectStore('tasks').put(task)),
      ...(data.deltas || []).map(delta => tx.objectStore('delta_queue').add(delta)),
      data.meta ? tx.objectStore('sync_meta').put(data.meta) : Promise.resolve(),
    ]);
    await tx.done;
  }
}

export const indexedDBService = new IndexedDBService();
export type { Task, DeltaChange, SyncMeta, Conflict };
