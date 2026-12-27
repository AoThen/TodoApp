import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import TaskForm from './TaskForm';
import { Category } from '../../services/indexedDB';

const cats: Category[] = [
  { id: 1, name: '工作', color: '#3b82f6', sort_order: 0 },
  { id: 2, name: '生活', color: '#10b981', sort_order: 1 },
];

describe('TaskForm', () => {
  it('输入标题后提交回调并清空输入', () => {
    const onAddTask = vi.fn();
    const { container } = render(<TaskForm onAddTask={onAddTask} categories={[]} />);

    const input = screen.getByPlaceholderText('输入新任务...');
    fireEvent.change(input, { target: { value: '  新任务  ' } });
    fireEvent.submit(container.querySelector('form')!);

    expect(onAddTask).toHaveBeenCalledWith('新任务', 0);
    expect((input as HTMLInputElement).value).toBe('');
  });

  it('空白标题不提交', () => {
    const onAddTask = vi.fn();
    const { container } = render(<TaskForm onAddTask={onAddTask} categories={[]} />);

    const input = screen.getByPlaceholderText('输入新任务...');
    fireEvent.change(input, { target: { value: '   ' } });
    fireEvent.submit(container.querySelector('form')!);

    expect(onAddTask).not.toHaveBeenCalled();
  });

  it('点击添加按钮等效提交', () => {
    const onAddTask = vi.fn();
    render(<TaskForm onAddTask={onAddTask} categories={[]} />);

    fireEvent.change(screen.getByPlaceholderText('输入新任务...'), { target: { value: '按钮提交' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));

    expect(onAddTask).toHaveBeenCalledWith('按钮提交', 0);
  });

  it('选择的分类随创建提交', () => {
    const onAddTask = vi.fn();
    render(<TaskForm onAddTask={onAddTask} categories={cats} />);

    fireEvent.change(screen.getByLabelText('任务分类'), { target: { value: '2' } });
    fireEvent.change(screen.getByPlaceholderText('输入新任务...'), { target: { value: '买菜' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));

    expect(onAddTask).toHaveBeenCalledWith('买菜', 2);
  });
});
