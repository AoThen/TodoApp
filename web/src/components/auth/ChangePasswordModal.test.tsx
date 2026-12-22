import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, act } from '@testing-library/react';
import ChangePasswordModal from './ChangePasswordModal';
import { apiService } from '../../services/api';

vi.mock('../../services/api', () => ({
  apiService: { changePassword: vi.fn() },
}));

const changePassword = apiService.changePassword as ReturnType<typeof vi.fn>;

async function fillAndSubmit(oldPw = 'current-1', newPw = 'NewPassw0rd!@#') {
  fireEvent.change(screen.getByPlaceholderText('当前密码'), { target: { value: oldPw } });
  fireEvent.change(screen.getByPlaceholderText('新密码'), { target: { value: newPw } });
  fireEvent.change(screen.getByPlaceholderText('确认新密码'), { target: { value: newPw } });
  await act(async () => {
    fireEvent.click(screen.getByRole('button', { name: /修改密码/ }));
  });
}

describe('ChangePasswordModal', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('改密成功回调新令牌', async () => {
    changePassword.mockResolvedValue({ access_token: 'new-tok', expires_in: 900, must_change_password: false });
    const onCompleted = vi.fn();
    render(<ChangePasswordModal onCompleted={onCompleted} />);

    await fillAndSubmit();

    expect(changePassword).toHaveBeenCalledWith('current-1', 'NewPassw0rd!@#');
    expect(onCompleted).toHaveBeenCalledWith('new-tok');
  });

  it('两次新密码不一致时内联报错且不发请求', async () => {
    changePassword.mockResolvedValue({ access_token: 't', expires_in: 900, must_change_password: false });
    const onCompleted = vi.fn();
    render(<ChangePasswordModal onCompleted={onCompleted} />);

    fireEvent.change(screen.getByPlaceholderText('当前密码'), { target: { value: 'current-1' } });
    fireEvent.change(screen.getByPlaceholderText('新密码'), { target: { value: 'NewPassw0rd!@#' } });
    fireEvent.change(screen.getByPlaceholderText('确认新密码'), { target: { value: 'other' } });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /修改密码/ }));
    });

    expect(screen.getByRole('alert')).toHaveTextContent('两次输入的新密码不一致');
    expect(changePassword).not.toHaveBeenCalled();
    expect(onCompleted).not.toHaveBeenCalled();
  });

  it('服务端 400 错误信息透出（如旧密码错误）', async () => {
    const axiosError = {
      response: { status: 400, data: { error: '旧密码错误' } },
      message: 'Request failed',
    };
    changePassword.mockRejectedValue(axiosError);
    render(<ChangePasswordModal onCompleted={vi.fn()} />);

    await fillAndSubmit('wrong-old', 'NewPassw0rd!@#');

    expect(screen.getByRole('alert')).toHaveTextContent('旧密码错误');
    expect(screen.queryByRole('button', { name: '提交中...' })).toBeNull();
    expect(screen.getByRole('button', { name: '修改密码' })).toBeEnabled();
  });

  it('非 400 错误显示通用失败提示', async () => {
    changePassword.mockRejectedValue(new Error('network down'));
    render(<ChangePasswordModal onCompleted={vi.fn()} />);

    await fillAndSubmit();

    expect(screen.getByRole('alert')).toHaveTextContent('修改密码失败，请重试');
  });

  it('提交中按钮禁用，成功前不可关闭（无关闭按钮）', async () => {
    let resolveChange!: (v: { access_token: string; expires_in: number; must_change_password: boolean }) => void;
    changePassword.mockReturnValue(new Promise((resolve) => { resolveChange = resolve; }));
    render(<ChangePasswordModal onCompleted={vi.fn()} />);

    fireEvent.change(screen.getByPlaceholderText('当前密码'), { target: { value: 'current-1' } });
    fireEvent.change(screen.getByPlaceholderText('新密码'), { target: { value: 'NewPassw0rd!@#' } });
    fireEvent.change(screen.getByPlaceholderText('确认新密码'), { target: { value: 'NewPassw0rd!@#' } });

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /修改密码/ }));
    });

    expect(screen.getByRole('button', { name: '提交中...' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: /取消|关闭/ })).not.toBeInTheDocument();

    await act(async () => {
      resolveChange({ access_token: 't2', expires_in: 900, must_change_password: false });
    });
  });
});
