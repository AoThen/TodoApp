import { describe, it, expect, vi, beforeEach } from 'vitest';
import axios from 'axios';
import { safeStorage } from '../utils/safeStorage';
import { setAccountScope } from '../utils/accountScope';
import { apiService } from './api';
import * as cryptoUtils from '../utils/crypto';

vi.mock('axios', () => {
  const client: any = vi.fn();
  client.get = vi.fn();
  client.post = vi.fn();
  client.patch = vi.fn();
  client.delete = vi.fn();
  client.interceptors = {
    request: { use: vi.fn() },
    response: { use: vi.fn() },
  };
  return {
    default: {
      create: vi.fn(() => client),
      __client: client,
    },
  };
});

vi.mock('../utils/crypto', () => ({
  encrypt: vi.fn(),
  decryptRaw: vi.fn(),
  isEncryptionConfigured: vi.fn(() => true),
}));

const getClient = (): any => (axios as any).__client;

const requestFulfilled = () => getClient().interceptors.request.use.mock.calls[0][0];
const requestRejected = () => getClient().interceptors.request.use.mock.calls[0][1];
const responseFulfilled = () => getClient().interceptors.response.use.mock.calls[0][0];
const responseRejected = () => getClient().interceptors.response.use.mock.calls[0][1];

describe('apiService', () => {
  beforeEach(() => {
    const client = getClient();
    client.mockReset();
    client.get.mockReset();
    client.post.mockReset();
    client.patch.mockReset();
    client.delete.mockReset();
    Object.defineProperty(window, 'location', {
      value: { href: '' },
      writable: true,
    });
    localStorage.clear();
    sessionStorage.clear();
    safeStorage.clearAppSession();
    setAccountScope(null);
  });

  it('getClient 返回内部 axios 实例', () => {
    expect(apiService.getClient()).toBe(getClient());
  });

  it('login 成功：存储 access_token 与过期时间并返回', async () => {
    getClient().post.mockResolvedValueOnce({
      data: { access_token: 'at-1', expires_in: 900 },
    });

    const result = await apiService.login('a@b.com', 'pw');

    expect(getClient().post).toHaveBeenCalledWith('/auth/login', { email: 'a@b.com', password: 'pw' });
    expect(result).toEqual({ access_token: 'at-1', expires_in: 900 });
    expect(safeStorage.get('access_token')).toBe('at-1');
    expect(sessionStorage.getItem('refresh_token')).toBeNull();
    expect(Number(safeStorage.get('token_expires_at'))).toBeGreaterThan(Date.now());
  });

  it('login 响应缺少 access_token 时抛错', async () => {
    getClient().post.mockResolvedValueOnce({ data: {} });

    await expect(apiService.login('a@b.com', 'pw')).rejects.toThrow('No tokens received');
  });

  it('login 网络失败时向上抛出错误', async () => {
    getClient().post.mockRejectedValueOnce(new Error('network'));

    await expect(apiService.login('a@b.com', 'pw')).rejects.toThrow('network');
  });

  it('refreshToken 成功时写入新 access_token', async () => {
    getClient().post.mockResolvedValueOnce({
      data: { access_token: 'at-2', expires_in: 900 },
    });

    await apiService.refreshToken();

    expect(getClient().post).toHaveBeenCalledWith('/auth/refresh');
    expect(safeStorage.get('access_token')).toBe('at-2');
  });

  it('refreshToken 瞬态失败(网络)时保留令牌并抛错', async () => {
    safeStorage.set('access_token', 'stale');
    getClient().post.mockRejectedValueOnce(new Error('network down'));

    await expect(apiService.refreshToken()).rejects.toThrow('network down');
    expect(safeStorage.get('access_token')).toBe('stale');
  });

  it('refreshToken 被服务端 401 拒绝时清理令牌并抛错', async () => {
    safeStorage.set('access_token', 'stale');
    const err: any = new Error('unauthorized');
    err.response = { status: 401 };
    getClient().post.mockRejectedValueOnce(err);

    await expect(apiService.refreshToken()).rejects.toBe(err);
    expect(safeStorage.get('access_token')).toBeNull();
  });

  it('refreshToken 被服务端 403 拒绝时清理令牌并抛错', async () => {
    safeStorage.set('access_token', 'stale');
    const err: any = new Error('forbidden');
    err.response = { status: 403 };
    getClient().post.mockRejectedValueOnce(err);

    await expect(apiService.refreshToken()).rejects.toBe(err);
    expect(safeStorage.get('access_token')).toBeNull();
  });

  it('logout：调用登出接口并清理本地令牌', async () => {
    safeStorage.set('access_token', 'at-3');
    getClient().post.mockResolvedValueOnce({ data: {} });

    await apiService.logout();

    expect(getClient().post).toHaveBeenCalledWith('/auth/logout');
    expect(safeStorage.get('access_token')).toBeNull();
    expect(sessionStorage.length).toBe(0);
  });

  it('logout：接口失败仍清理本地令牌', async () => {
    safeStorage.set('access_token', 'at-4');
    getClient().post.mockRejectedValueOnce(new Error('boom'));

    await apiService.logout();

    expect(safeStorage.get('access_token')).toBeNull();
  });

  it('isTokenExpired：无记录/已过期/未过期三分支', () => {
    expect(apiService.isTokenExpired()).toBe(true);

    safeStorage.set('token_expires_at', String(Date.now() - 1000));
    expect(apiService.isTokenExpired()).toBe(true);

    safeStorage.set('token_expires_at', String(Date.now() + 60000));
    expect(apiService.isTokenExpired()).toBe(false);
  });

  it('getTasks：拼接查询参数并跳过空值', async () => {
    getClient().get.mockResolvedValueOnce({ data: { tasks: [], pagination: {} } });

    await apiService.getTasks({ page: 2, status: 'todo', search: '', priority: undefined });

    expect(getClient().get).toHaveBeenCalledWith('/tasks?page=2&status=todo');
  });

  it('getTasks：无参数时使用空查询串', async () => {
    getClient().get.mockResolvedValueOnce({ data: { tasks: [], pagination: {} } });

    await apiService.getTasks();

    expect(getClient().get).toHaveBeenCalledWith('/tasks?');
  });

  it('任务 CRUD：create/delete 请求转发', async () => {
    getClient().post.mockResolvedValueOnce({ data: { id: 1, title: 't' } });
    getClient().delete.mockResolvedValueOnce({ data: {} });

    await apiService.createTask({ title: 't' } as any);
    await apiService.deleteTask(1);

    expect(getClient().post).toHaveBeenCalledWith('/tasks', { title: 't' });
    expect(getClient().delete).toHaveBeenCalledWith('/tasks/1');
  });

  it('getTask：服务端主键 id 映射为本地模型 server_id', async () => {
    getClient().get.mockResolvedValueOnce({
      data: { id: 42, local_id: 'l-1', title: 't', status: 'todo', priority: 'high', server_version: 3 },
    });

    const task = await apiService.getTask(42);

    expect(getClient().get).toHaveBeenCalledWith('/tasks/42');
    expect(task).toMatchObject({ server_id: 42, title: 't', server_version: 3 });
    expect((task as unknown as Record<string, unknown>).id).toBeUndefined();
  });

  it('分类接口：列表/新增/更名/删除 请求转发与响应解包', async () => {
    const catList = [{ id: 1, name: '工作', color: '#3b82f6', sort_order: 0 }];
    getClient().get.mockResolvedValueOnce({ data: catList });
    expect(await apiService.getCategories()).toEqual(catList);

    getClient().post.mockResolvedValueOnce({ data: { id: 4, name: '健身', color: '#8b5cf6', sort_order: 3 } });
    await apiService.createCategory('健身');
    expect(getClient().post).toHaveBeenCalledWith('/categories', { name: '健身' });

    getClient().patch.mockResolvedValueOnce({ data: { id: 4, name: '跑步', color: '#8b5cf6', sort_order: 3 } });
    await apiService.renameCategory(4, '跑步');
    expect(getClient().patch).toHaveBeenCalledWith('/categories/4', { name: '跑步' });

    getClient().delete.mockResolvedValueOnce({ data: { status: 'deleted', tasks_reassigned: 2 } });
    await apiService.deleteCategory(4);
    expect(getClient().delete).toHaveBeenCalledWith('/categories/4');
  });

  it('getTasks：category 参数透传（空值跳过）', async () => {
    getClient().get.mockResolvedValueOnce({ data: { tasks: [], pagination: { page: 1, pages: 1, total: 0 } } });
    await apiService.getTasks({ page: 1, category: '0' });
    expect(getClient().get).toHaveBeenLastCalledWith(expect.stringContaining('category=0'));

    getClient().get.mockResolvedValueOnce({ data: { tasks: [], pagination: { page: 1, pages: 1, total: 0 } } });
    await apiService.getTasks({ page: 1, category: undefined });
    // 逐次校验：上一次调用不应再携带 category（not.toHaveBeenCalledWith 会命中历史调用）
    const calls = getClient().get.mock.calls.map((c: unknown[]) => c[0] as string);
    expect(calls[calls.length - 1]).not.toContain('category=');
  });

  it('sync：提交增量变更并返回同步结果', async () => {
    getClient().post.mockResolvedValueOnce({ data: { server_changes: [], client_changes: [], last_cursor: 7 } });

    await apiService.sync(7, []);

    expect(getClient().post).toHaveBeenCalledWith('/sync', { last_cursor: 7, changes: [] });
  });

  it('exportTasks：以 blob 响应类型请求导出', async () => {
    const blob = new Blob(['x']);
    getClient().get.mockResolvedValueOnce({ data: blob });

    const result = await apiService.exportTasks('csv');

    expect(getClient().get).toHaveBeenCalledWith('/export', {
      params: { type: 'tasks', format: 'csv' },
      responseType: 'blob',
    });
    expect(result).toBe(blob);
  });

  it('importTasks / batchDeleteTasks / restoreTask 请求转发', async () => {
    getClient().post.mockResolvedValue({ data: { imported: 1 } });
    getClient().delete.mockResolvedValue({ data: {} });

    await apiService.importTasks({ items: [] });
    await apiService.batchDeleteTasks([1, 2]);
    await apiService.restoreTask(7);

    expect(getClient().post).toHaveBeenCalledWith('/import', { items: [] });
    expect(getClient().delete).toHaveBeenCalledWith('/tasks/batch', { data: { task_ids: [1, 2] } });
    expect(getClient().post).toHaveBeenCalledWith('/tasks/7/restore');
  });

  it('用户与设备接口：getCurrentUser/getDevices/initPairing/pairDevice/regenerateKey/revokeDevice', async () => {
    getClient().get.mockResolvedValue({ data: {} });
    getClient().post.mockResolvedValue({ data: {} });
    getClient().delete.mockResolvedValue({ data: {} });

    await apiService.getCurrentUser();
    await apiService.getDevices();
    await apiService.initPairing();
    await apiService.initPairing('tablet', 'dev-9');
    await apiService.pairDevice({ key: 'k', device_type: 'web', device_id: 'd1', client_public_key: 'pub' });
    await apiService.regenerateKey('d1');
    await apiService.revokeDevice('d1');

    expect(getClient().get).toHaveBeenCalledWith('/users/me');
    expect(getClient().get).toHaveBeenCalledWith('/devices');
    expect(getClient().post).toHaveBeenCalledWith('/devices/pair/init', { device_type: 'web', device_id: undefined });
    expect(getClient().post).toHaveBeenCalledWith('/devices/pair/init', { device_type: 'tablet', device_id: 'dev-9' });
    expect(getClient().post).toHaveBeenCalledWith('/devices/pair', { key: 'k', device_type: 'web', device_id: 'd1', client_public_key: 'pub' });
    expect(getClient().post).toHaveBeenCalledWith('/devices/d1/regenerate');
    expect(getClient().delete).toHaveBeenCalledWith('/devices/d1');
  });

  it('请求拦截器：注入 Authorization 与 X-Request-ID', async () => {
    safeStorage.set('access_token', 'tok-1');
    const config: any = { headers: {} };

    const result = await requestFulfilled()(config);

    expect(result.headers.Authorization).toBe('Bearer tok-1');
    expect(result.headers['X-Request-ID']).toBeTruthy();
  });

  it('请求拦截器：无令牌时仅注入请求 ID', async () => {
    const config: any = { headers: {} };

    const result = await requestFulfilled()(config);

    expect(result.headers.Authorization).toBeUndefined();
    expect(result.headers['X-Request-ID']).toBeTruthy();
  });

  it('请求拦截器：错误直接 reject', async () => {
    const err = new Error('req fail');

    await expect(requestRejected()(err)).rejects.toBe(err);
  });

  it('响应拦截器：解包 {success, data} 包裹结构', async () => {
    const response = { data: { success: true, data: { id: 1 } } };

    const result = await responseFulfilled()(response);

    expect(result.data).toEqual({ id: 1 });
  });

  it('响应拦截器：数组与普通对象不解包', async () => {
    const arrayResponse = { data: [1, 2, 3] };
    const plainResponse = { data: { id: 1 } };

    expect((await responseFulfilled()(arrayResponse)).data).toEqual([1, 2, 3]);
    expect((await responseFulfilled()(plainResponse)).data).toEqual({ id: 1 });
  });

  it('401 刷新请求自身失败：清理令牌、跳转登录并抛错', async () => {
    safeStorage.set('access_token', 'stale');
    const error: any = {
      config: { url: '/auth/refresh' },
      response: { status: 401 },
      message: 'unauthorized',
    };

    await expect(responseRejected()(error)).rejects.toThrow('Refresh token invalid');
    expect(safeStorage.get('access_token')).toBeNull();
    expect(window.location.href).toBe('/login');
  });

  it('401 冷启动探测（_probe）：不强制登出不跳转，仅抛错', async () => {
    safeStorage.set('access_token', 'stale');
    const error: any = {
      config: { url: '/auth/refresh', _probe: true },
      response: { status: 401 },
      message: 'unauthorized',
    };

    await expect(responseRejected()(error)).rejects.toThrow();
    expect(window.location.href).not.toBe('/login');
  });

  it('401 业务请求：刷新成功后携带新令牌重放请求', async () => {
    safeStorage.set('access_token', 'old');
    getClient().post.mockResolvedValueOnce({ data: { access_token: 'new-at', expires_in: 900 } });
    getClient().mockResolvedValueOnce({ data: { ok: true } });
    const error: any = {
      config: { url: '/tasks', headers: {} },
      response: { status: 401 },
      message: 'unauthorized',
    };

    const result = await responseRejected()(error);

    expect(getClient().post).toHaveBeenCalledWith('/auth/refresh');
    expect(error.config._retry).toBe(true);
    expect(error.config.headers.Authorization).toBe('Bearer new-at');
    expect(result.data).toEqual({ ok: true });
  });

  it('401 业务请求：重试超过 3 次终止并跳转登录', async () => {
    const error: any = {
      config: { url: '/tasks', _retryCount: 3 },
      response: { status: 401 },
      message: 'unauthorized',
    };

    await expect(responseRejected()(error)).rejects.toThrow('Token refresh failed after multiple attempts');
    expect(safeStorage.get('access_token')).toBeNull();
    expect(window.location.href).toBe('/login');
  });

  it('401 业务请求：刷新瞬态失败时保留令牌、不跳转并抛出原错误', async () => {
    safeStorage.set('access_token', 'keep');
    getClient().post.mockRejectedValueOnce(new Error('refresh exploded'));
    const error: any = {
      config: { url: '/tasks', headers: {} },
      response: { status: 401 },
      message: 'unauthorized',
    };

    await expect(responseRejected()(error)).rejects.toThrow('refresh exploded');
    expect(safeStorage.get('access_token')).toBe('keep');
    expect(window.location.href).not.toBe('/login');
  });

  it('401 业务请求：刷新被服务端 401 拒绝时清理令牌并跳转登录', async () => {
    safeStorage.set('access_token', 'stale');
    const rerr: any = new Error('refresh rejected');
    rerr.response = { status: 401 };
    getClient().post.mockRejectedValueOnce(rerr);
    const error: any = {
      config: { url: '/tasks', headers: {} },
      response: { status: 401 },
      message: 'unauthorized',
    };

    await expect(responseRejected()(error)).rejects.toBe(rerr);
    expect(safeStorage.get('access_token')).toBeNull();
    expect(window.location.href).toBe('/login');
  });

  it('401 业务请求：并发刷新共享同一次请求，不重复调用刷新接口', async () => {
    safeStorage.set('access_token', 'stale');
    let resolveRefresh!: (v: { data: { access_token: string; expires_in: number } }) => void;
    getClient().post.mockImplementationOnce(() => new Promise(resolve => { resolveRefresh = resolve; }));

    const makeErr = (): any => ({
      config: { url: '/tasks', headers: {} },
      response: { status: 401 },
      message: 'unauthorized',
    });

    const first = responseRejected()(makeErr());
    const second = responseRejected()(makeErr());
    await new Promise(r => setTimeout(r, 0));
    expect(getClient().post).toHaveBeenCalledTimes(1);

    resolveRefresh({ data: { access_token: 'fresh-token', expires_in: 3600 } });
    await Promise.all([first, second]);
    expect(safeStorage.get('access_token')).toBe('fresh-token');
  });

  it('does not replay an old request into another account', async () => {
    setAccountScope('first', '1');
    const config = await requestFulfilled()({ url: '/tasks', headers: {} });
    setAccountScope('second', '2');
    const error = { config, response: { status: 401 }, message: 'unauthorized' };
    await expect(responseRejected()(error)).rejects.toThrow('会话已切换');
    expect(getClient().post).not.toHaveBeenCalled();
    expect(getClient()).not.toHaveBeenCalled();
  });

  it('does not adopt a refresh Cookie for a different account', async () => {
    setAccountScope('first', '1');
    const different = `header.${btoa(JSON.stringify({ sub: '2' }))}.signature`;
    getClient().post.mockResolvedValueOnce({ data: { access_token: different, expires_in: 900 } });
    await expect(apiService.refreshToken()).rejects.toThrow('会话已切换');
    expect(safeStorage.get('access_token')).toBeNull();
  });

  it('非 401 错误：开发模式下记录日志并原样抛出', async () => {
    const consoleSpy = vi.spyOn(console, 'error').mockImplementation(() => {});
    const error: any = { config: { url: '/tasks' }, response: { status: 500 }, message: 'server error' };

    await expect(responseRejected()(error)).rejects.toBe(error);
    consoleSpy.mockRestore();
  });
});

describe('apiService HTTP 加密拦截器', () => {
  beforeEach(() => {
    vi.mocked(cryptoUtils.encrypt).mockReset();
    vi.mocked(cryptoUtils.decryptRaw).mockReset();
    vi.mocked(cryptoUtils.isEncryptionConfigured).mockReset().mockResolvedValue(true);
  });

  function makeConfig(url: string, method: string, data?: unknown): any {
    return { url, method, data, headers: {} };
  }

  it('POST /sync 有密钥时加密请求体并附加设备头', async () => {
    vi.mocked(cryptoUtils.encrypt).mockResolvedValue('ENC-B64');
    localStorage.setItem('todoapp_web_device_id', 'web-dev-1');
    safeStorage.set('access_token', 'at-1');

    const config = makeConfig('/sync', 'post', { last_cursor: 3, changes: [] });
    const out = await requestFulfilled()(config);

    expect(cryptoUtils.encrypt).toHaveBeenCalledWith(JSON.stringify({ last_cursor: 3, changes: [] }));
    expect(out.data).toBe('ENC-B64');
    expect(out.headers['X-Encrypted']).toBe('true');
    expect(out.headers['X-Accept-Encrypted']).toBe('true');
    expect(out.headers['Content-Type']).toBe('application/octet-stream');
    expect(out.headers['X-Device-ID']).toBe('web-dev-1');
    expect(out.responseType).toBe('arraybuffer');
  });

  it('POST /sync 缺少设备密钥时 fail-closed 拒绝明文', async () => {
    vi.mocked(cryptoUtils.isEncryptionConfigured).mockResolvedValue(false);

    const config = makeConfig('/sync', 'post', { last_cursor: 0, changes: [] });
    await expect(requestFulfilled()(config)).rejects.toThrow('设备未配对或密钥不可用');
    expect(cryptoUtils.encrypt).not.toHaveBeenCalled();
  });

  it('GET /tasks 与 POST /import 不加密（非加密路径）', async () => {
    const getCfg = makeConfig('/tasks?page=1', 'get');
    await requestFulfilled()(getCfg);
    expect(cryptoUtils.encrypt).not.toHaveBeenCalled();
    expect(getCfg.headers['X-Encrypted']).toBeUndefined();

    const importCfg = makeConfig('/import', 'post', { items: [] });
    await requestFulfilled()(importCfg);
    expect(cryptoUtils.encrypt).not.toHaveBeenCalled();
    expect(importCfg.headers['X-Encrypted']).toBeUndefined();
  });

  it('已加密请求（刷新重试复用 config）幂等不二次加密', async () => {
    vi.mocked(cryptoUtils.encrypt).mockResolvedValue('ENC-B64');
    const config = {
      url: '/sync',
      method: 'post',
      data: 'ENC-B64',
      headers: { 'X-Encrypted': 'true' },
    };
    await requestFulfilled()(config);
    expect(cryptoUtils.encrypt).not.toHaveBeenCalled();
    expect(config.data).toBe('ENC-B64');
  });

  it('加密响应（原始字节）解密后走统一解包', async () => {
    vi.mocked(cryptoUtils.decryptRaw).mockResolvedValue(JSON.stringify({ success: true, data: { tasks: [1] } }));
    const buffer = new Uint8Array([0, 1, 2, 3]).buffer;

    const out = await responseFulfilled()({
      data: buffer,
      headers: { 'x-encrypted': 'true' },
    });

    expect(cryptoUtils.decryptRaw).toHaveBeenCalled();
    expect(out.data).toEqual({ tasks: [1] });
  });

  it('明文响应不受加密拦截影响', async () => {
    const out = await responseFulfilled()({
      data: { success: true, data: { ok: 1 } },
      headers: {},
    });
    expect(cryptoUtils.decryptRaw).not.toHaveBeenCalled();
    expect(out.data).toEqual({ ok: 1 });
  });
});
