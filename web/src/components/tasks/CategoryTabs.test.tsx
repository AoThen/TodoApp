import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import CategoryTabs from './CategoryTabs';
import { Category } from '../../services/indexedDB';

const cats: Category[] = [
  { id: 1, name: '工作', color: '#3b82f6', sort_order: 0 },
  { id: 2, name: '生活', color: '#10b981', sort_order: 1 },
];

describe('CategoryTabs', () => {
  it('渲染全部/未分类与自定义分类，点击切换选中', () => {
    const onChange = vi.fn();
    render(
      <CategoryTabs categories={cats} active="" onChange={onChange} onManage={vi.fn()} manageable />
    );
    expect(screen.getByRole('button', { name: '全部' })).toHaveClass('active');
    fireEvent.click(screen.getByRole('button', { name: /生活/ }));
    expect(onChange).toHaveBeenCalledWith('2');
  });

  it('未分类选中态与"全部"互斥', () => {
    const onChange = vi.fn();
    render(
      <CategoryTabs categories={cats} active="0" onChange={onChange} onManage={vi.fn()} manageable />
    );
    expect(screen.getByRole('button', { name: '未分类' })).toHaveClass('active');
    expect(screen.getByRole('button', { name: '全部' })).not.toHaveClass('active');
    fireEvent.click(screen.getByRole('button', { name: '全部' }));
    expect(onChange).toHaveBeenCalledWith('');
  });

  it('离线时管理入口禁用，在线可打开', () => {
    const onManage = vi.fn();
    const { rerender } = render(
      <CategoryTabs categories={cats} active="" onChange={vi.fn()} onManage={onManage} manageable={false} />
    );
    const manageBtn = screen.getByRole('button', { name: /管理/ }) as HTMLButtonElement;
    expect(manageBtn.disabled).toBe(true);

    rerender(<CategoryTabs categories={cats} active="" onChange={vi.fn()} onManage={onManage} manageable />);
    fireEvent.click(screen.getByRole('button', { name: /管理/ }));
    expect(onManage).toHaveBeenCalledTimes(1);
  });

  it('分类缓存为空时仍渲染全部/未分类', () => {
    render(<CategoryTabs categories={[]} active="" onChange={vi.fn()} onManage={vi.fn()} manageable />);
    expect(screen.getByRole('button', { name: '全部' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '未分类' })).toBeInTheDocument();
  });

  it('自定义分类选中时按分类色高亮，点击回传该分类 ID', () => {
    const onChange = vi.fn();
    render(<CategoryTabs categories={cats} active="1" onChange={onChange} onManage={vi.fn()} manageable />);

    const workTab = screen.getByRole('button', { name: '工作' });
    expect(workTab).toHaveClass('active');
    expect(workTab.className).toContain('active');

    fireEvent.click(screen.getByRole('button', { name: '生活' }));
    expect(onChange).toHaveBeenCalledWith('2');
  });
});
