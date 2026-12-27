import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import TaskEditModal from './TaskEditModal';
import { Task, Category } from '../../services/indexedDB';

const baseTask: Task = {
  local_id: 'local-9',
  user_id: 'u1',
  server_version: 2,
  title: '旧标题',
  description: '旧备注',
  status: 'todo',
  priority: 'medium',
  due_at: '2026-12-01T00:00:00Z',
  created_at: '2026-11-01T00:00:00Z',
  updated_at: '2026-11-01T00:00:00Z',
  is_deleted: false,
  last_modified: '2026-11-01T00:00:00Z',
};

function setup(overrides: Partial<Task> = {}, categories: Category[] = []) {
  const onSave = vi.fn();
  const onClose = vi.fn();
  render(
    <TaskEditModal task={{ ...baseTask, ...overrides }} onSave={onSave} onClose={onClose} categories={categories} />
  );
  return { onSave, onClose };
}

describe('TaskEditModal', () => {
  it('以任务现有值初始化表单（due_at 取日期部分）', () => {
    setup();
    expect(screen.getByDisplayValue('旧标题')).toBeInTheDocument();
    expect(screen.getByDisplayValue('旧备注')).toBeInTheDocument();
    expect(screen.getByDisplayValue('2026-12-01')).toBeInTheDocument();
  });

  it('编辑后保存回调携带合并字段', () => {
    const { onSave } = setup();
    fireEvent.change(screen.getByDisplayValue('旧标题'), { target: { value: '新标题' } });
    // 状态/优先级/循环/分类是 select（role=combobox）：[0]=状态，[1]=优先级，[2]=循环，[3]=分类
    fireEvent.change(screen.getAllByRole('combobox')[0], { target: { value: 'done' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    expect(onSave).toHaveBeenCalledTimes(1);
    expect(onSave).toHaveBeenCalledWith({
      title: '新标题',
      description: '旧备注',
      status: 'done',
      priority: 'medium',
      due_at: '2026-12-01',
      category_id: 0,
      recurrence_type: '',
      recurrence_series_id: undefined,
    });
  });

  it('选择分类后保存携带 category_id', () => {
    const cats: Category[] = [{ id: 5, name: '工作', color: '#3b82f6', sort_order: 0 }];
    const { onSave } = setup({ category_id: 0 }, cats);
    // 组合框：[0]=状态，[1]=优先级，[2]=循环，[3]=分类
    fireEvent.change(screen.getAllByRole('combobox')[3], { target: { value: '5' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    const payload = onSave.mock.calls[0][0] as Partial<Task>;
    expect(payload.category_id).toBe(5);
  });

  it('设置循环规则后保存携带 recurrence_type 与新生成的系列 ID', () => {
    const { onSave } = setup();
    // 组合框：[0]=状态，[1]=优先级，[2]=循环
    fireEvent.change(screen.getAllByRole('combobox')[2], { target: { value: 'weekly' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    const payload = onSave.mock.calls[0][0] as Partial<Task>;
    expect(payload.recurrence_type).toBe('weekly');
    expect(payload.recurrence_series_id).toBeTruthy();
  });

  it('crypto.randomUUID 抛错时回退到 series- 兜底系列 ID', () => {
    const uuidSpy = vi.spyOn(crypto, 'randomUUID').mockImplementation(() => {
      throw new Error('uuid unavailable');
    });
    const { onSave } = setup();
    fireEvent.change(screen.getAllByRole('combobox')[2], { target: { value: 'weekly' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    const payload = onSave.mock.calls[0][0] as Partial<Task>;
    expect(payload.recurrence_series_id).toMatch(/^series-/);
    uuidSpy.mockRestore();
  });

  it('已有系列 ID 的任务保存时保持系列不变', () => {
    const { onSave } = setup({ recurrence_type: 'weekly', recurrence_series_id: 'series-keep' });
    fireEvent.change(screen.getAllByRole('combobox')[2], { target: { value: 'weekly' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    const payload = onSave.mock.calls[0][0] as Partial<Task>;
    expect(payload.recurrence_type).toBe('weekly');
    expect(payload.recurrence_series_id).toBe('series-keep');
  });

  it('标题为空白时保存按钮禁用', () => {
    setup({ title: '   ' });
    expect(screen.getByRole('button', { name: '保存' })).toBeDisabled();
  });

  it('点击遮罩关闭弹窗，点击弹窗内部不关闭', () => {
    const { onClose } = setup();
    fireEvent.click(screen.getByRole('button', { name: '保存' })); // 内部点击
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.click(screen.getByText('编辑任务').closest('.task-edit-overlay') as HTMLElement);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('点击取消与关闭按钮均触发 onClose', () => {
    const { onClose } = setup();
    fireEvent.click(screen.getByRole('button', { name: '取消' }));
    fireEvent.click(screen.getByRole('button', { name: '关闭' }));
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it('稀疏任务（空描述/无截止时间/无循环）初始化空表单', () => {
    setup({ description: '', due_at: undefined, recurrence_type: undefined });
    // 标题保留，备注与截止日期为空值
    expect(screen.getByDisplayValue('旧标题')).toBeInTheDocument();
    expect(screen.getByPlaceholderText('补充说明…')).toHaveValue('');
    const dateInput = document.querySelector('input[type="date"]') as HTMLInputElement | null;
    expect(dateInput?.value).toBe('');
    // 循环下拉回到"不重复"（value 为空串）
    const selects = screen.getAllByRole('combobox');
    expect((selects[2] as HTMLSelectElement).value).toBe('');
  });

  it('任务属性切换时表单随 useEffect 同步到新任务', () => {
    const onSave = vi.fn();
    const onClose = vi.fn();
    const taskA: Task = { ...baseTask, title: '任务A', status: 'todo', description: '备注A' };
    const taskB: Task = { ...baseTask, title: '任务B', status: 'done', description: '备注B', due_at: undefined };
    const { rerender } = render(<TaskEditModal task={taskA} onSave={onSave} onClose={onClose} />);
    expect(screen.getByDisplayValue('任务A')).toBeInTheDocument();

    rerender(<TaskEditModal task={taskB} onSave={onSave} onClose={onClose} />);
    expect(screen.getByDisplayValue('任务B')).toBeInTheDocument();
    expect(screen.getByDisplayValue('备注B')).toBeInTheDocument();
    expect((screen.getAllByRole('combobox')[0] as HTMLSelectElement).value).toBe('done');
    const dateInput2 = document.querySelector('input[type="date"]') as HTMLInputElement | null;
    expect(dateInput2?.value).toBe('');
  });
});
