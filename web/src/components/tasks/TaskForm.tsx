import React, { memo, useState, useCallback, FormEvent } from 'react';
import { Category } from '../../services/indexedDB';

interface TaskFormProps {
  onAddTask: (title: string, categoryId: number) => void;
  /** 本地分类缓存（离线可用；空列表 = 尚未拉取到，仅"未分类"可选） */
  categories: Category[];
}

const TaskForm: React.FC<TaskFormProps> = memo(({ onAddTask, categories }) => {
  const [title, setTitle] = useState('');
  const [categoryId, setCategoryId] = useState<number>(0);

  const handleSubmit = useCallback((e: FormEvent) => {
    e.preventDefault();
    if (title.trim()) {
      onAddTask(title.trim(), categoryId);
      setTitle('');
    }
  }, [title, categoryId, onAddTask]);

  return (
    <form onSubmit={handleSubmit} className="task-form">
      <input
        type="text"
        value={title}
        onChange={(e) => setTitle(e.target.value)}
        placeholder="输入新任务..."
        className="task-input"
      />
      <select
        value={String(categoryId)}
        onChange={(e) => setCategoryId(Number(e.target.value))}
        className="task-form-category"
        aria-label="任务分类"
      >
        <option value="0">未分类</option>
        {categories.map((c) => (
          <option key={c.id} value={String(c.id)}>{c.name}</option>
        ))}
      </select>
      <button type="submit" className="add-task-btn">添加</button>
    </form>
  );
});

TaskForm.displayName = 'TaskForm';

export default TaskForm;
