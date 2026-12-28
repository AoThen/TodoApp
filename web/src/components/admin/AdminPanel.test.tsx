import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import AdminPanel from './AdminPanel';
import { apiService } from '../../services/api';

vi.mock('../../services/api', () => ({
  // admin.ts 在模块加载即 new AdminService() 调 apiService.getClient()，
  // 本测试导入 AdminPanel 会经 TailnetKeys→admin.ts 触发该构造，须提供 getClient 桩
  apiService: {
    getCurrentUser: vi.fn(),
    getClient: () => ({ get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() }),
  },
}));

vi.mock('./UserManagement', () => ({ default: () => <div data-testid="tab-users">用户管理内容</div> }));
vi.mock('./SystemLogs', () => ({ default: () => <div data-testid="tab-logs">系统日志内容</div> }));
vi.mock('./SystemConfig', () => ({ default: () => <div data-testid="tab-config">系统配置内容</div> }));

const mockedGetCurrentUser = vi.mocked(apiService.getCurrentUser);
const me = (role?: string) => ({ id: 1, email: 'admin@example.com', role } as Awaited<ReturnType<typeof apiService.getCurrentUser>>);

describe('AdminPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('权限校验期间显示加载中', () => {
    mockedGetCurrentUser.mockReturnValue(new Promise(() => {}));
    render(<AdminPanel onBack={vi.fn()} />);
    expect(screen.getByText('加载中...')).toBeInTheDocument();
  });

  it('当前用户是管理员时渲染管理面板与默认用户管理标签', async () => {
    mockedGetCurrentUser.mockResolvedValue(me('admin'));
    render(<AdminPanel onBack={vi.fn()} />);

    await waitFor(() => expect(screen.getByText('管理面板')).toBeInTheDocument());
    expect(screen.getByTestId('tab-users')).toBeInTheDocument();
    expect(screen.queryByTestId('tab-logs')).not.toBeInTheDocument();
  });

  it('当前用户非管理员时显示无权限提示', async () => {
    mockedGetCurrentUser.mockResolvedValue(me('user'));
    render(<AdminPanel onBack={vi.fn()} />);

    await waitFor(() => expect(screen.getByText('您没有管理员权限')).toBeInTheDocument());
  });

  it('会话未返回 role 时显示无权限提示', async () => {
    mockedGetCurrentUser.mockResolvedValue(me(undefined));
    render(<AdminPanel onBack={vi.fn()} />);

    await waitFor(() => expect(screen.getByText('您没有管理员权限')).toBeInTheDocument());
  });

  it('权限校验失败时显示错误提示', async () => {
    mockedGetCurrentUser.mockRejectedValue(new Error('network'));
    render(<AdminPanel onBack={vi.fn()} />);
    await waitFor(() => expect(screen.getByText('无法验证管理员权限')).toBeInTheDocument());
  });

  it('标签页切换渲染对应子面板', async () => {
    mockedGetCurrentUser.mockResolvedValue(me('admin'));
    render(<AdminPanel onBack={vi.fn()} />);
    await waitFor(() => expect(screen.getByText('管理面板')).toBeInTheDocument());

    fireEvent.click(screen.getByText('系统日志'));
    expect(screen.getByTestId('tab-logs')).toBeInTheDocument();

    fireEvent.click(screen.getByText('系统配置'));
    expect(screen.getByTestId('tab-config')).toBeInTheDocument();

    fireEvent.click(screen.getByText('用户管理'));
    expect(screen.getByTestId('tab-users')).toBeInTheDocument();
  });

  it('返回按钮触发 onBack', async () => {
    const onBack = vi.fn();
    mockedGetCurrentUser.mockResolvedValue(me('admin'));
    render(<AdminPanel onBack={onBack} />);
    await waitFor(() => expect(screen.getByText('返回应用')).toBeInTheDocument());

    fireEvent.click(screen.getByText('返回应用'));
    expect(onBack).toHaveBeenCalledTimes(1);
  });
});
