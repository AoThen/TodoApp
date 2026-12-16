import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import ConfirmDialog from './ConfirmDialog';

describe('ConfirmDialog', () => {
  it('点击确认按钮触发 onConfirm', () => {
    const onConfirm = vi.fn();
    render(<ConfirmDialog title="删除任务" message="确定删除？" onConfirm={onConfirm} onCancel={vi.fn()} />);
    fireEvent.click(screen.getByRole('button', { name: '确定' }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it('取消按钮与遮罩点击均触发 onCancel', () => {
    const onCancel = vi.fn();
    const onConfirm = vi.fn();
    render(<ConfirmDialog title="t" message="m" onConfirm={onConfirm} onCancel={onCancel} />);
    fireEvent.click(screen.getByRole('button', { name: '取消' }));
    expect(onCancel).toHaveBeenCalledTimes(1);
    // 点击内容区不应冒泡到遮罩
    fireEvent.click(screen.getByText('m'));
    expect(onCancel).toHaveBeenCalledTimes(1);
    // 点击遮罩
    fireEvent.click(screen.getByText('m').closest('.modal-content')!.parentElement as HTMLElement);
    expect(onCancel).toHaveBeenCalledTimes(2);
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it('支持自定义确认按钮文案', () => {
    render(<ConfirmDialog title="t" message="m" confirmText="删除" onConfirm={vi.fn()} onCancel={vi.fn()} />);
    expect(screen.getByRole('button', { name: '删除' })).toBeInTheDocument();
  });
});
