import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import type { ComponentProps } from 'react';
import CategoryManager from './CategoryManager';
import { apiService } from '../../services/api';
import { Category } from '../../services/indexedDB';

vi.mock('../../services/api', () => ({
  apiService: {
    createCategory: vi.fn(),
    renameCategory: vi.fn(),
    deleteCategory: vi.fn(),
  },
}));

const cats: Category[] = [
  { id: 1, name: '工作', color: '#3b82f6', sort_order: 0 },
  { id: 2, name: '生活', color: '#10b981', sort_order: 1 },
];

function setup(overrides: Partial<ComponentProps<typeof CategoryManager>> = {}) {
  const onChanged = vi.fn();
  const onDeleted = vi.fn();
  const onClose = vi.fn();
  render(
    <CategoryManager
      categories={cats}
      onChanged={onChanged}
      onDeleted={onDeleted}
      onClose={onClose}
      {...overrides}
    />
  );
  return { onChanged, onDeleted, onClose };
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe('CategoryManager', () => {
  it('新增分类成功后回传合并列表', async () => {
    vi.mocked(apiService.createCategory).mockResolvedValue({ id: 3, name: '健身', color: '#8b5cf6', sort_order: 2 });
    const { onChanged } = setup();

    fireEvent.change(screen.getByPlaceholderText(/新分类名称/), { target: { value: '健身' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));

    await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(1));
    const next = vi.mocked(onChanged).mock.calls[0][0];
    expect(next).toHaveLength(3);
    expect(next[2]).toMatchObject({ id: 3, name: '健身' });
  });

  it('新增重名分类（409）显示服务端错误消息', async () => {
    vi.mocked(apiService.createCategory).mockRejectedValue({
      response: { data: { error: '分类已存在' } },
    });
    setup();

    fireEvent.change(screen.getByPlaceholderText(/新分类名称/), { target: { value: '工作' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));

    expect(await screen.findByText('分类已存在')).toBeInTheDocument();
  });

  it('行内重命名保存成功后回传更新列表', async () => {
    vi.mocked(apiService.renameCategory).mockResolvedValue({ id: 1, name: '上班', color: '#3b82f6', sort_order: 0 });
    const { onChanged } = setup();

    fireEvent.click(screen.getAllByRole('button', { name: '重命名' })[0]);
    const input = screen.getByDisplayValue('工作') as HTMLInputElement;
    fireEvent.change(input, { target: { value: '上班' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));

    await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(1));
    const next = vi.mocked(onChanged).mock.calls[0][0];
    expect(next.find((c: Category) => c.id === 1)?.name).toBe('上班');
  });

  it('删除需二次确认：确认后回传剩余列表并携带被删分类', async () => {
    vi.mocked(apiService.deleteCategory).mockResolvedValue({ status: 'deleted', tasks_reassigned: 2 });
    const { onDeleted } = setup();

    fireEvent.click(screen.getAllByRole('button', { name: '删除' })[0]);
    expect(screen.getByText('删除后其任务将归入「未分类」')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '确认删除' }));

    await waitFor(() => expect(onDeleted).toHaveBeenCalledTimes(1));
    const [deleted, next] = vi.mocked(onDeleted).mock.calls[0];
    expect(deleted.id).toBe(1);
    expect(next).toHaveLength(1);
    expect(next[0].name).toBe('生活');
  });

  it('删除取消后不触发回传', async () => {
    const { onDeleted } = setup();
    fireEvent.click(screen.getAllByRole('button', { name: '删除' })[0]);
    fireEvent.click(screen.getAllByRole('button', { name: '取消' })[0]);
    expect(onDeleted).not.toHaveBeenCalled();
    expect(await screen.findByText('工作')).toBeInTheDocument();
  });

  it('重命名失败显示兜底文案且列表不变', async () => {
    vi.mocked(apiService.renameCategory).mockRejectedValue(new Error('network down'));
    const { onChanged } = setup();

    fireEvent.click(screen.getAllByRole('button', { name: '重命名' })[0]);
    const input = screen.getByDisplayValue('工作') as HTMLInputElement;
    fireEvent.change(input, { target: { value: '坏名' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));

    expect(await screen.findByText('重命名失败')).toBeInTheDocument();
    expect(onChanged).not.toHaveBeenCalled();
  });

  it('删除失败显示服务端错误消息且列表不变', async () => {
    vi.mocked(apiService.deleteCategory).mockRejectedValue({
      response: { data: { error: '删除失败：任务数超限' } },
    });
    const { onDeleted } = setup();

    fireEvent.click(screen.getAllByRole('button', { name: '删除' })[0]);
    fireEvent.click(screen.getByRole('button', { name: '确认删除' }));

    expect(await screen.findByText('删除失败：任务数超限')).toBeInTheDocument();
    expect(onDeleted).not.toHaveBeenCalled();
  });
});
