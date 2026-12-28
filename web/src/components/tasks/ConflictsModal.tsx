import React, { useState, useEffect, useRef } from 'react';
import { toast } from 'react-toastify';
import { syncManager } from '../../services/syncManager';
import { indexedDBService, Task, Conflict } from '../../services/indexedDB';
import { apiService } from '../../services/api';

const FIELD_LABELS: Record<string, string> = {
  title: '标题',
  description: '描述',
  status: '状态',
  priority: '优先级',
};

const fieldNameLabel = (name: string) => FIELD_LABELS[name] || name;

const ConflictsModal: React.FC = () => {
  const [conflicts, setConflicts] = useState<Conflict[]>([]);
  const [show, setShow] = useState(false);
  // 本地已解决的冲突 ID：事件重载若读到旧快照（含已解决项）时过滤掉，避免已解决冲突"复活"
  const resolvedIdsRef = useRef<Set<number>>(new Set());

  useEffect(() => {
    // 挂载时加载存量冲突：刷新页面/重新打开后未决冲突仍可解决，
    // 且解决入口不因"只监听实时事件"而丢失
    let mounted = true;
    indexedDBService.getConflicts().then(list => {
      const fresh = list.filter(c => !c.id || !resolvedIdsRef.current.has(c.id));
      if (mounted && fresh.length > 0) {
        setConflicts(fresh);
        setShow(true);
      }
    }).catch(() => {});

    const handleConflicts = (newConflicts: Conflict[]) => {
      // 事件只作触发信号：冲突记录已在 addConflict 去重落库，
      // 从库重载全量列表（与挂载加载同一数据源），避免 UI 内 append 产生重复项。
      // 挂载守卫 + 已解决 ID 过滤：重载 await 期间被解决的冲突不会被旧快照复活，
      // 卸载后也不会 setState
      indexedDBService.getConflicts()
        .then(list => {
          if (!mounted) return;
          const fresh = list.filter(c => !c.id || !resolvedIdsRef.current.has(c.id));
          if (fresh.length > 0) {
            setConflicts(fresh);
            setShow(true);
          }
        })
        .catch(() => {});
      if (newConflicts.length > 0) {
        toast.warning(`检测到 ${newConflicts.length} 个冲突需要解决`);
      }
    };

    syncManager.onConflicts(handleConflicts);
    return () => {
      mounted = false;
      syncManager.removeConflictListener(handleConflicts);
    };
  }, []);

  // 用服务端返回值覆盖本地任务，并清理该任务滞留的 update delta
  const overwriteLocalWithServer = async (
  localTask: Task,
  serverId: number,
  server: { title?: string; description?: string; status?: Task['status']; priority?: Task['priority']; due_at?: string | null; server_version: number; updated_at: string }
): Promise<void> => {
  await indexedDBService.updateTask(localTask.local_id, {
    server_version: server.server_version,
    updated_at: server.updated_at,
    is_deleted: false,
    title: server.title ?? localTask.title,
    description: server.description ?? localTask.description,
    status: server.status ?? localTask.status,
    priority: server.priority ?? localTask.priority,
    due_at: server.due_at ?? localTask.due_at,
  });
  await indexedDBService.clearDeltasByTask({
    localIds: [localTask.local_id],
    serverIds: [localTask.server_id ?? serverId],
  });
};

  // 清除冲突记录并登记为"已解决"，事件重载读到旧快照时据此过滤
  const forgetConflict = async (id: number): Promise<void> => {
    resolvedIdsRef.current.add(id);
    await indexedDBService.clearConflict(id);
  };

  const resolveConflict = async (index: number, resolution: 'local' | 'server') => {
    const conflict = conflicts[index];
    if (!conflict?.id) return;

    try {
      if (resolution === 'local') {
        // 保留本地：把本地完整字段作为一次正常更新入队。
        // 冲突记录里的 local_id 是 delta 队列 ID（与任务 local_id 不同命名空间），
        // 因此按 server_id 定位本地任务；CV 优先取冲突记录附带的 server_version（合并后版本）。
        const localTask = conflict.server_id
          ? await indexedDBService.getTaskByServerId(conflict.server_id)
          : undefined;
        if (!localTask || !conflict.server_id) {
          toast.error('本地版本数据缺失，已保留服务器版本');
          await forgetConflict(conflict.id);
        } else {
          const clientVersion = conflict.server_version ?? localTask.server_version;
          // 全量本地快照重放（对齐 Android 端全量重放语义）：分类/排序/循环字段仅在本地
          // 确有值时携带（显式 0/空串也是本地值），避免缺省 payload 误清服务端配置
          const payload: Record<string, unknown> = {
            id: conflict.server_id,
            title: localTask.title,
            description: localTask.description,
            status: localTask.status,
            priority: localTask.priority,
          };
          // 仅在本地确有截止时间时携带，避免误清服务端已设置的 due_at
          if (localTask.due_at) {
            payload.due_at = localTask.due_at;
          }
          if (localTask.category_id !== undefined) {
            payload.category_id = localTask.category_id;
          }
          if (localTask.sort_order !== undefined) {
            payload.sort_order = localTask.sort_order;
          }
          // 空串表示用户清除了循环，须显式携带（服务端空串 = 清除规则）
          if (localTask.recurrence_type !== undefined) {
            payload.recurrence_type = localTask.recurrence_type;
          }
          if (localTask.recurrence_series_id) {
            payload.recurrence_series_id = localTask.recurrence_series_id;
          }
          await syncManager.enqueueLocalChange('update', payload, clientVersion);
          await forgetConflict(conflict.id);
          toast.success('已保留本地版本');
        }
      } else {
        // 使用服务器版本：拉取服务端最新内容覆盖本地，并清掉该任务滞留的待同步编辑。
        // 旧实现只删冲突记录——本地 IndexedDB 仍保留冲突前的旧内容，
        // 后续任何编辑都以这份旧快照为基础重放，服务端合并结果被回退
        if (!conflict.server_id) {
          await forgetConflict(conflict.id);
          toast.success('已使用服务器版本');
        } else {
          const localTask = await indexedDBService.getTaskByServerId(conflict.server_id);
          let serverTask: Task | null = null;
          try {
            serverTask = await apiService.getTask(conflict.server_id);
          } catch (err) {
            // 任务已被删除（404/410）：本地同步软删、清滞留增量与冲突记录。
            // 其他失败（网络/5xx）：保留冲突记录，用户可重新点击重试
            const axErr = err as { response?: { status?: number } };
            const status = axErr?.response?.status;
            if (status === 404 || status === 410) {
              if (localTask) {
                await indexedDBService.updateTask(localTask.local_id, { is_deleted: true });
                await indexedDBService.clearDeltasByTask({
                  localIds: [localTask.local_id],
                  serverIds: [conflict.server_id],
                });
              }
              await forgetConflict(conflict.id);
              toast.success('任务已删除，本地已同步');
              setConflicts(prev => prev.filter((_, i) => i !== index));
              if (conflicts.length <= 1) setShow(false);
            } else {
              toast.error('获取服务器版本失败，冲突保留');
            }
            return;
          }
          if (!serverTask) {
            // 服务端未返回任务数据：冲突记录清理，以本地版本为准（保留本地内容）
            await forgetConflict(conflict.id);
            toast.error('服务器版本数据缺失，已保留本地版本');
          } else if (!localTask) {
          // 本地无此任务（不应发生）：把服务端任务插入本地，供后续编辑/删除
          await indexedDBService.upsertTask({
            ...serverTask,
            local_id: `server-${serverTask.server_id}`,
          });
          await forgetConflict(conflict.id);
          toast.success('已使用服务器版本');
        } else {
          await overwriteLocalWithServer(localTask, conflict.server_id, serverTask);
          await forgetConflict(conflict.id);
          toast.success('已使用服务器版本');
        }
        }
      }

      setConflicts(prev => prev.filter((_, i) => i !== index));

      if (conflicts.length <= 1) {
        setShow(false);
      }
    } catch (error) {
      console.error('Resolve conflict failed:', error);
      toast.error('解决冲突失败');
    }
  };

  if (!show) {
    return null;
  }

  return (
    <div className="conflicts-modal">
      <div className="conflicts-content">
        <h2>冲突解决</h2>
        {conflicts.length === 0 ? (
          <p>没有待解决的冲突</p>
        ) : (
          <div className="conflicts-list">
            {conflicts.map((conflict, index) => (
              <div key={index} className="conflict-item">
                <p><strong>冲突 #{index + 1}</strong></p>
                <p>原因: {conflict.reason}</p>
                {Array.isArray(conflict.conflicts) && conflict.conflicts.length > 0 && (
                  <div className="conflict-fields">
                    {conflict.conflicts.map((field: { field_name: string; server_value: unknown; client_value: unknown }, fieldIndex: number) => (
                      <p key={fieldIndex}>
                        {fieldNameLabel(field.field_name)}：服务器「{String(field.server_value ?? '')}」 vs 本地「{String(field.client_value ?? '')}」
                      </p>
                    ))}
                  </div>
                )}
                <div className="conflict-options">
                  <button onClick={() => resolveConflict(index, 'local')}>保留本地</button>
                  <button onClick={() => resolveConflict(index, 'server')}>使用服务器</button>
                </div>
              </div>
            ))}
          </div>
        )}
        <button onClick={() => { setShow(false); setConflicts([]); }}>关闭</button>
      </div>
    </div>
  );
};

export default ConflictsModal;
