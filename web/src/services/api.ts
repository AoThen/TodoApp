import axios, { AxiosInstance, AxiosError, AxiosRequestConfig } from 'axios';
import { Task, DeltaChange } from './indexedDB';

import { safeStorage } from '../utils/safeStorage';
import { encrypt, decryptRaw, isEncryptionConfigured } from '../utils/crypto';
// 默认同源相对路径：Go 静态托管 / Vite dev 代理 / Nginx 反代下均指向当前站点，
// 避免把 localhost 烧进生产构建；分离部署时显式设置 VITE_API_URL 覆盖
const API_BASE_URL = import.meta.env.VITE_API_URL || '/api/v1';
const REQUEST_TIMEOUT = 30000;

// 网页设备编号（与 deviceKey.ts 的 getOrCreateWebDeviceId 同键；不能直接导入——
// deviceKey.ts 依赖本模块的 apiService，会产生循环依赖，故直接读存储键）
const DEVICE_ID_STORAGE_KEY = 'todoapp_web_device_id';

// 与服务端 EncryptionMiddleware.ShouldEncrypt 及 Android CryptoInterceptor 语义严格对齐：
// 仅 /sync 与 /tasks 的非 GET 请求加密；auth、devices（配对）、admin、export、GET 查询一律明文
function shouldEncryptRequest(url: string | undefined, method: string | undefined): boolean {
  const path = url || '';
  const isTarget = path.endsWith('/sync') || path.includes('/tasks');
  return isTarget && (method || 'GET').toUpperCase() !== 'GET';
}

// 服务端明确拒绝令牌(401/403/423)时才应登出;网络中断/超时/5xx 属瞬态错误,
// 不应据此清令牌,否则弱网下会被强制退出登录
function isAuthRejection(error: unknown): boolean {
  const status = (error as AxiosError).response?.status;
  // 423 账户锁定：与 401/403 一并触发强制登出，避免锁定账户继续持有会话
  return status === 401 || status === 403 || status === 423;
}

class ApiService {
  private client: AxiosInstance;
  private refreshPromise: Promise<void> | null = null;

  constructor() {
    this.client = axios.create({
      baseURL: API_BASE_URL,
      headers: {
        'Content-Type': 'application/json',
      },
      timeout: REQUEST_TIMEOUT,
      withCredentials: true,
    });

    this.client.interceptors.request.use(
      async (config) => {
        const token = this.getAccessToken();
        if (token) {
          config.headers.Authorization = `Bearer ${token}`;
        }
        config.headers['X-Request-ID'] = this.generateRequestId();

        // 统一携带设备标识，服务端据此选择该设备密钥（与 Android CryptoInterceptor 对齐）
        let deviceId = '';
        try {
          deviceId = localStorage.getItem(DEVICE_ID_STORAGE_KEY) || '';
        } catch {
          // 隐私模式下 localStorage 不可用：跳过设备头，不影响明文请求
        }
        if (deviceId) {
          config.headers['X-Device-ID'] = deviceId;
        }

        const method = (config.method || 'get').toUpperCase();
        const hasBody = config.data !== undefined && config.data !== null && config.data !== '';
        // 已加密请求（如 401 刷新重试复用原 config）幂等：不重复加密
        const alreadyEncrypted =
          typeof config.data === 'string' && config.headers['X-Encrypted'] === 'true';

        if (shouldEncryptRequest(config.url, method) && hasBody && !alreadyEncrypted) {
          if (!isEncryptionConfigured()) {
            // fail-closed：需要加密的接口缺密钥时直接失败，绝不降级明文（与 Android 一致）
            throw new Error('设备未配对或密钥不可用');
          }
          // 请求体 base64(nonce||ciphertext)，服务端 Decrypt 中间件按同格式解包
          config.data = await encrypt(JSON.stringify(config.data));
          config.headers['Content-Type'] = 'application/octet-stream';
          config.headers['X-Encrypted'] = 'true';
          // 请求加密响应为原始字节 nonce||ciphertext，强制 arraybuffer 避免文本化损坏
          config.headers['X-Accept-Encrypted'] = 'true';
          config.responseType = 'arraybuffer';
        }

        return config;
      },
      (error) => Promise.reject(error)
    );

    this.client.interceptors.response.use(
      async (response) => {
        // 加密响应：原始字节 nonce(12B)||GCM 密文 → 解回 JSON，再进入统一解包
        if (
          response.headers?.['x-encrypted'] === 'true' &&
          response.data instanceof ArrayBuffer
        ) {
          response.data = JSON.parse(await decryptRaw(new Uint8Array(response.data)));
        }
        // 后端统一返回 {success, data} 包裹结构；此处解包，使调用方直接拿到业务数据
        const body = response.data;
        if (
          body &&
          typeof body === 'object' &&
          'success' in body &&
          'data' in body &&
          !Array.isArray(body)
        ) {
          response.data = (body as { data: unknown }).data;
        }
        return response;
      },
      async (error: AxiosError) => {
        const originalRequest = error.config as unknown as { _retry?: boolean; _retryCount?: number; url?: string } & Record<string, unknown>;

        // 刷新请求自身 401：refresh cookie 已失效，直接终止，避免刷新递归死锁
        if (error.response?.status === 401 && originalRequest.url?.includes('/auth/refresh')) {
          this.forceLogout();
          throw new Error('Refresh token invalid');
        }

        if (error.response?.status === 401 && !originalRequest._retry) {
          originalRequest._retry = true;
          originalRequest._retryCount = (originalRequest._retryCount || 0) + 1;

          if (originalRequest._retryCount > 3) {
            this.forceLogout();
            throw new Error('Token refresh failed after multiple attempts');
          }

          try {
            // 并发 401 时所有等待者共享同一次刷新；
            // 只有创建者负责清理引用，避免某个等待者提前置 null 导致重复刷新
            if (!this.refreshPromise) {
              const refresh = this.performTokenRefresh();
              this.refreshPromise = refresh;
              void refresh.finally(() => {
                if (this.refreshPromise === refresh) this.refreshPromise = null;
              }).catch(() => { /* 拒绝由下方 await 统一处理 */ });
            }

            await this.refreshPromise;

            const newToken = safeStorage.get('access_token');
            if (newToken) {
              originalRequest.headers = {
                ...(originalRequest.headers as Record<string, string>),
                'Authorization': `Bearer ${newToken}`
              };
            }

            return this.client(originalRequest as AxiosRequestConfig);
          } catch (refreshError) {
            // 仅服务端明确拒绝(401/403/423)时登出;瞬态错误保留会话,避免弱网强制登出
            if (isAuthRejection(refreshError)) {
              this.forceLogout();
            }
            throw refreshError;
          }
        }

        if (import.meta.env.DEV) {
          console.error('API Error:', error.message);
        }

        throw error;
      }
    );
  }

  private generateRequestId(): string {
    return `${Date.now()}-${Math.random().toString(36).substr(2, 9)}`;
  }

  private getAccessToken(): string | null {
    const token = safeStorage.get('access_token');
    return token || null;
  }

  private getRefreshToken(): string | null {
    return safeStorage.get('refresh_token');
  }

  private clearTokens(): void {
    safeStorage.clearAppSession();
  }

  // 强制登出（被动 401）：仅清凭据并跳转登录页，本地任务数据保留——
  // 同一账号重新登录可无缝续传离线数据；数据归属由 user_email 标识，
  // 切换其他账号登录时由 App 层检测并确认清理
  private forceLogout(): void {
    this.clearTokens();
    window.location.href = '/login';
  }

  getClient(): AxiosInstance {
    return this.client;
  }

  async login(email: string, password: string): Promise<{
    access_token: string;
    expires_in: number;
  }> {
    try {
      const response = await this.client.post('/auth/login', { email, password });
      // refresh_token 由后端写入 HttpOnly cookie，响应体仅含 access_token
      const { access_token, expires_in } = response.data;

      if (!access_token) {
        throw new Error('No tokens received');
      }

      safeStorage.set('access_token', access_token);
      safeStorage.remove('refresh_token');
      safeStorage.set('token_expires_at', String(Date.now() + expires_in * 1000));

      return { access_token, expires_in };
    } catch (error) {
      if (import.meta.env.DEV) {
        console.error('Login error:', error);
      }
      throw error;
    }
  }

  async refreshToken(): Promise<void> {
    return this.performTokenRefresh();
  }

  private async performTokenRefresh(): Promise<void> {
    // 刷新令牌在 HttpOnly cookie 中随请求自动携带
    try {
      const response = await this.client.post('/auth/refresh');
      const { access_token, expires_in } = response.data;

      if (!access_token) {
        // 服务端 2xx 却未下发令牌:会话异常,清理后抛错
        this.clearTokens();
        throw new Error('No access token received from refresh');
      }

      safeStorage.set('access_token', access_token);
      safeStorage.remove('refresh_token');
      safeStorage.set('token_expires_at', String(Date.now() + expires_in * 1000));
    } catch (error) {
      // 仅服务端明确拒绝时清理令牌;瞬态错误保留会话,交由上层重试
      if (isAuthRejection(error)) {
        this.clearTokens();
      }
      throw error;
    }
  }

  async logout(): Promise<void> {
    try {
      // refresh token 在 HttpOnly cookie 中，后端从 cookie 吊销并清除
      await this.client.post('/auth/logout');
    } catch (error) {
      if (import.meta.env.DEV) {
        console.warn('Logout API call failed:', error);
      }
    } finally {
      this.clearTokens();
    }
  }

  isTokenExpired(): boolean {
    const expiresAt = safeStorage.get('token_expires_at');
    if (!expiresAt) return true;
    return Date.now() > parseInt(expiresAt, 10);
  }

  // Task operations
  async getTasks(params?: {
    page?: number;
    page_size?: number;
    status?: string;
    priority?: string;
    search?: string;
    sort_by?: string;
    sort_order?: string;
  }): Promise<{ tasks: Task[]; pagination: any }> {
    const queryParams = new URLSearchParams();
    if (params) {
      Object.entries(params).forEach(([key, value]) => {
        if (value !== undefined && value !== '') {
          queryParams.append(key, String(value));
        }
      });
    }
    const response = await this.client.get(`/tasks?${queryParams}`);
    return response.data;
  }

  async createTask(task: Partial<Task>): Promise<Task> {
    const response = await this.client.post('/tasks', task);
    return response.data;
  }

  async deleteTask(id: number): Promise<void> {
    await this.client.delete(`/tasks/${id}`);
  }

  /** 获取单个任务（冲突解决"使用服务器版本"时拉取最新内容覆盖本地）。
   *  服务端 DTO 主键为 id，本地模型为 server_id，在此完成映射 */
  async getTask(id: number): Promise<Task> {
    const response = await this.client.get<Record<string, unknown>>(`/tasks/${id}`);
    const raw = response.data;
    const { id: serverId, ...rest } = raw as { id?: number };
    return {
      ...rest,
      server_id: serverId ?? id,
    } as unknown as Task;
  }

  // Sync operations
  async sync(lastCursor: number, changes: DeltaChange[]): Promise<{
    server_changes: Array<{
      id: number;
      server_version: number;
      title?: string;
      updated_at: string;
      is_deleted: boolean;
    }>;
    client_changes: Array<{
      local_id: string;
      server_id: number;
      op: string;
      /** 拒绝原因：validation_error / not_found / already_deleted / missing_id / duplicate_insert / version_conflict */
      reason?: string;
      /** insert 回执携带任务当前版本号（幂等重发时可能 >1），客户端回写本地版本必须用它 */
      server_version?: number;
    }>;
    /** 服务端变更序列水位：下一轮同步原样回传（0 = 尚无基线，拉全量历史） */
    last_cursor: number;
    conflicts: Array<{
      local_id: string;
      server_id: number;
      reason: string;
      options: string[];
      /** 字段级冲突明细（服务端智能合并时下发） */
      conflicts?: Array<{
        field_name: string;
        server_value: unknown;
        client_value: unknown;
      }>;
      server_version?: number;
    }>;
  }> {
    const response = await this.client.post('/sync', {
      last_cursor: lastCursor,
      changes,
    });
    return response.data;
  }

  // Export operations
  async exportTasks(format: 'json' | 'csv'): Promise<Blob> {
    const response = await this.client.get('/export', {
      params: { type: 'tasks', format },
      responseType: 'blob',
    });
    return response.data;
  }

  async importTasks(data: unknown): Promise<{ status: string; imported: number; skipped: number; inserted_ids: number[] }> {
    const response = await this.client.post('/import', data);
    return response.data;
  }

  async batchDeleteTasks(taskIds: number[]) {
    return this.client.delete('/tasks/batch', { data: { task_ids: taskIds } });
  }

  async restoreTask(taskId: number) {
    return this.client.post(`/tasks/${taskId}/restore`);
  }

  // User operations
  async getCurrentUser(): Promise<{ id: number; email: string }> {
    const response = await this.client.get('/users/me');
    return response.data;
  }

  // Device operations
  async getDevices(): Promise<{ devices: Array<{
    id: number;
    device_type: string;
    device_id: string;
    server_url: string;
    paired_at: string;
    last_seen: string;
    is_active: boolean;
  }>; count?: number }> {
    const response = await this.client.get('/devices');
    return response.data;
  }

  async initPairing(deviceType: string = 'web', deviceId?: string): Promise<{
    key: string;
    device_id: string;
    server_url: string;
    expires_at: string;
  }> {
    const response = await this.client.post('/devices/pair/init', {
      device_type: deviceType,
      device_id: deviceId,
    });
    return response.data;
  }

  async pairDevice(data: {
    key: string;
    device_type: string;
    device_id: string;
    client_public_key: string;
  }): Promise<{
    status: string;
    device_id: string;
    server_url: string;
    wrapped_key: string;
    server_public_key: string;
    nonce: string;
    key_exchange: string;
  }> {
    const response = await this.client.post('/devices/pair', data);
    return response.data;
  }

  async regenerateKey(deviceId: string): Promise<{ new_key: string }> {
    const response = await this.client.post(`/devices/${deviceId}/regenerate`);
    return response.data;
  }

  async revokeDevice(deviceId: string): Promise<void> {
    await this.client.delete(`/devices/${deviceId}`);
  }
}

export const apiService = new ApiService();
