import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import TailnetKeys from './TailnetKeys';
import { adminService } from '../../services/admin';

vi.mock('../../services/admin', () => ({
  adminService: {
    getConfig: vi.fn(),
    setConfig: vi.fn(),
    getTailnetKeys: vi.fn(),
    addTailnetKeys: vi.fn(),
    deleteTailnetKey: vi.fn(),
    releaseTailnetKey: vi.fn(),
  },
}));

const mocked = vi.mocked(adminService);

const AVAILABLE = {
  id: 1,
  key_value: 'tskey-api-testkey0001',
  status: 'available' as const,
  created_at: '2026-01-01T00:00:00Z',
};
const CLAIMED = {
  id: 2,
  key_value: 'tskey-api-testkey0002',
  status: 'claimed' as const,
  claimed_by_device_id: 'android-abc123',
  claimed_at: '2026-01-02T00:00:00Z',
  created_at: '2026-01-01T00:00:00Z',
};

describe('TailnetKeys', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocked.getConfig.mockResolvedValue({ tailnet_control_url: 'https://headscale.example.com' });
    mocked.setConfig.mockResolvedValue(undefined);
    mocked.getTailnetKeys.mockResolvedValue({ keys: [AVAILABLE, CLAIMED], count: 2 });
    mocked.addTailnetKeys.mockResolvedValue({ inserted: 2 });
    mocked.deleteTailnetKey.mockResolvedValue(undefined);
    mocked.releaseTailnetKey.mockResolvedValue(undefined);
  });

  it('加载期间显示 loading', () => {
    mocked.getConfig.mockReturnValue(new Promise(() => {}));
    render(<TailnetKeys />);
    expect(screen.getByText('加载中...')).toBeInTheDocument();
  });

  it('渲染控制面地址与密钥池（脱敏展示，未认领可删，已认领不可删）', async () => {
    render(<TailnetKeys />);
    await waitFor(() => expect(screen.getByDisplayValue('https://headscale.example.com')).toBeInTheDocument());
    expect(screen.getByText('tskey-ap…0001')).toBeInTheDocument();
    expect(screen.getByText('未认领')).toBeInTheDocument();
    expect(screen.getByText('已认领 · 设备 android-abc123')).toBeInTheDocument();
    // 仅未认领条目有删除按钮
    expect(screen.getAllByRole('button', { name: '删除' })).toHaveLength(1);
  });

  it('已认领密钥可释放（不可直接删除）', async () => {
    render(<TailnetKeys />);
    const release = await screen.findByRole('button', { name: '释放（可重新下发）' });
    fireEvent.click(release);
    await waitFor(() => expect(mocked.releaseTailnetKey).toHaveBeenCalledWith(CLAIMED.id));
    expect(await screen.findByText('密钥已释放，可重新下发')).toBeInTheDocument();
  });

  it('保存控制面地址调用 setConfig', async () => {
    render(<TailnetKeys />);
    const input = await screen.findByLabelText('Headscale 控制面地址');
    fireEvent.change(input, { target: { value: 'https://hs.internal.example' } });
    fireEvent.click(screen.getByRole('button', { name: '保存控制面地址' }));
    await waitFor(() => expect(mocked.setConfig).toHaveBeenCalledWith(
      'tailnet_control_url', 'https://hs.internal.example', 'Headscale 控制面地址',
    ));
    expect(await screen.findByText('控制面地址已保存')).toBeInTheDocument();
  });

  it('http 控制面地址显示明文警告', async () => {
    render(<TailnetKeys />);
    const input = await screen.findByLabelText('Headscale 控制面地址');
    fireEvent.change(input, { target: { value: 'http://hs.internal.example:8080' } });
    expect(await screen.findByRole('alert')).toHaveTextContent('警告：控制面地址使用明文 http');
  });

  it('批量录入：按行拆分调 addTailnetKeys 并刷新列表', async () => {
    render(<TailnetKeys />);
    await screen.findByDisplayValue('https://headscale.example.com');
    const textarea = screen.getByLabelText('一次性密钥输入');
    fireEvent.change(textarea, { target: { value: 'tskey-one\n\ntskey-two  \n' } });
    fireEvent.click(screen.getByRole('button', { name: '录入密钥池' }));
    await waitFor(() => expect(mocked.addTailnetKeys).toHaveBeenCalledWith(['tskey-one', 'tskey-two']));
    expect(await screen.findByText('已录入 2 条密钥')).toBeInTheDocument();
  });

  it('录入为空时内联报错且不发请求', async () => {
    render(<TailnetKeys />);
    await screen.findByDisplayValue('https://headscale.example.com');
    fireEvent.click(screen.getByRole('button', { name: '录入密钥池' }));
    expect(await screen.findByText('请至少录入一个密钥（每行一个）')).toBeInTheDocument();
    expect(mocked.addTailnetKeys).not.toHaveBeenCalled();
  });

  it('删除未认领密钥调用 deleteTailnetKey', async () => {
    render(<TailnetKeys />);
    await screen.findByText('未认领');
    fireEvent.click(screen.getByRole('button', { name: '删除' }));
    await waitFor(() => expect(mocked.deleteTailnetKey).toHaveBeenCalledWith(1));
    expect(await screen.findByText('密钥已删除')).toBeInTheDocument();
  });

  it('加载失败显示错误提示', async () => {
    mocked.getTailnetKeys.mockRejectedValue(new Error('boom'));
    render(<TailnetKeys />);
    expect(await screen.findByText('加载内网直连配置失败')).toBeInTheDocument();
  });
});
