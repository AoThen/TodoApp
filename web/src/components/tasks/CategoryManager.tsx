import React, { useState, FormEvent } from 'react';
import { AxiosError } from 'axios';
import { Category } from '../../services/indexedDB';
import { apiService } from '../../services/api';

export interface CategoryManagerProps {
  categories: Category[];
  /** 新增/更名成功后回传最新列表（调用方更新状态与本地缓存） */
  onChanged: (next: Category[]) => void;
  /** 删除成功后回传（调用方本地归零任务、刷新列表） */
  onDeleted: (deleted: Category, next: Category[]) => void;
  onClose: () => void;
}

// 服务端分类错误消息（{success:false,error}）提取，缺省回退文案
const apiErrorMessage = (e: unknown, fallback: string): string => {
  const data = (e as AxiosError | null | undefined)?.response?.data as { error?: string } | undefined;
  return (data && typeof data.error === 'string' && data.error) || fallback;
};

// 分类管理（在线操作）：新增 / 行内更名 / 删除（删除时其任务归"未分类"）
const CategoryManager: React.FC<CategoryManagerProps> = ({ categories, onChanged, onDeleted, onClose }) => {
  const [newName, setNewName] = useState('');
  const [addError, setAddError] = useState('');
  const [adding, setAdding] = useState(false);
  const [editingId, setEditingId] = useState<number | null>(null);
  const [editName, setEditName] = useState('');
  const [deleteId, setDeleteId] = useState<number | null>(null);
  const [rowError, setRowError] = useState('');
  const [busy, setBusy] = useState(false);

  const handleAdd = async (e: FormEvent) => {
    e.preventDefault();
    if (adding || !newName.trim()) return;
    setAdding(true);
    setAddError('');
    try {
      const created = await apiService.createCategory(newName.trim());
      onChanged([...categories, created]);
      setNewName('');
    } catch (err) {
      setAddError(apiErrorMessage(err, '创建分类失败'));
    } finally {
      setAdding(false);
    }
  };

  const startRename = (c: Category) => {
    setEditingId(c.id);
    setEditName(c.name);
    setRowError('');
  };

  const confirmRename = async (id: number) => {
    const name = editName.trim();
    if (!name) return;
    setBusy(true);
    setRowError('');
    try {
      const renamed = await apiService.renameCategory(id, name);
      onChanged(categories.map((c) => (c.id === id ? { ...c, name: renamed.name } : c)));
      setEditingId(null);
    } catch (err) {
      setRowError(apiErrorMessage(err, '重命名失败'));
    } finally {
      setBusy(false);
    }
  };

  const confirmDelete = async () => {
    if (deleteId == null) return;
    const target = categories.find((c) => c.id === deleteId);
    setBusy(true);
    setRowError('');
    try {
      await apiService.deleteCategory(deleteId);
      onDeleted(target ?? { id: deleteId, name: '', color: '', sort_order: 0 }, categories.filter((c) => c.id !== deleteId));
      setDeleteId(null);
    } catch (err) {
      setRowError(apiErrorMessage(err, '删除分类失败'));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="category-manager-mask" onClick={onClose}>
      <div className="category-manager" onClick={(e) => e.stopPropagation()}>
        <div className="category-manager-header">
          <h3>管理分类</h3>
          <button className="category-manager-close" onClick={onClose} aria-label="关闭">×</button>
        </div>

        <form className="category-add" onSubmit={handleAdd}>
          <input
            value={newName}
            onChange={(e) => setNewName(e.target.value)}
            placeholder="新分类名称（1-20 字符）"
            maxLength={20}
            disabled={adding}
          />
          <button type="submit" disabled={adding || !newName.trim()}>
            添加
          </button>
        </form>
        {addError && <div className="category-form-error">{addError}</div>}

        <ul className="category-list">
          {categories.map((c) => (
            <li key={c.id} className="category-item">
              {editingId === c.id ? (
                <>
                  <input
                    className="category-rename-input"
                    value={editName}
                    onChange={(e) => setEditName(e.target.value)}
                    maxLength={20}
                    autoFocus
                  />
                  <button className="category-action" disabled={busy || !editName.trim()} onClick={() => void confirmRename(c.id)}>
                    保存
                  </button>
                  <button className="category-action" disabled={busy} onClick={() => setEditingId(null)}>
                    取消
                  </button>
                </>
              ) : deleteId === c.id ? (
                <>
                  <span className="category-name">
                    <span className="category-dot" style={{ background: c.color }} aria-hidden="true" />
                    {c.name}
                  </span>
                  <span className="category-delete-hint">删除后其任务将归入「未分类」</span>
                  <button className="category-action danger" disabled={busy} onClick={() => void confirmDelete()}>
                    确认删除
                  </button>
                  <button className="category-action" disabled={busy} onClick={() => setDeleteId(null)}>
                    取消
                  </button>
                </>
              ) : (
                <>
                  <span className="category-name">
                    <span className="category-dot" style={{ background: c.color }} aria-hidden="true" />
                    {c.name}
                  </span>
                  <button className="category-action" onClick={() => startRename(c)} title="重命名">
                    重命名
                  </button>
                  <button className="category-action danger" onClick={() => { setDeleteId(c.id); setRowError(''); }} title="删除">
                    删除
                  </button>
                </>
              )}
            </li>
          ))}
        </ul>
        {rowError && <div className="category-form-error">{rowError}</div>}
      </div>
    </div>
  );
};

export default CategoryManager;
