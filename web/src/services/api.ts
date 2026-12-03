import axios, { AxiosInstance, AxiosError, AxiosRequestConfig } from 'axios';
import { Task, DeltaChange } from './indexedDB';

// 默认同源相对路径：Go 静态托管 / Vite dev 代理 / Nginx 反代下均指向当前站点，
// 避免把 localhost 烧进生产构建；分离部署时显式设置 VITE_API_URL 覆盖
const API_BASE_URL = import.meta.env.VITE_API_URL || '/api/v1';
const REQUEST_TIMEOUT = 30000;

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
      (config) => {
        const token = this.getAccessToken();
        if (token) {
          config.headers.Authorization = `Bearer ${token}`;
        }
        config.headers['X-Request-ID'] = this.generateRequestId();
        return config;
      },
      (error) => Promise.reject(error)
    );

    this.client.interceptors.response.use(
      (response) => {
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
            if (!this.refreshPromise) {
              this.refreshPromise = this.performTokenRefresh();
            }

            await this.refreshPromise;
            this.refreshPromise = null;

            const newToken = localStorage.getItem('access_token');
            if (newToken) {
              originalRequest.headers = {
                ...(originalRequest.headers as Record<string, string>),
                'Authorization': `Bearer ${newToken}`
              };
            }

            return this.client(originalRequest as AxiosRequestConfig);
          } catch (refreshError) {
            this.refreshPromise = null;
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
    const token = localStorage.getItem('access_token');
    return token || null;
  }

  private getRefreshToken(): string | null {
    return localStorage.getItem('refresh_token');
  }

  private clearTokens(): void {
    localStorage.removeItem('access_token');
    localStorage.removeItem('refresh_token');
    localStorage.removeItem('token_expires_at');
    sessionStorage.clear();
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

      localStorage.setItem('access_token', access_token);
      localStorage.removeItem('refresh_token');
      localStorage.setItem('token_expires_at', String(Date.now() + expires_in * 1000));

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

      localStorage.setItem('access_token', access_token);
      localStorage.removeItem('refresh_token');
      localStorage.setItem('token_expires_at', String(Date.now() + expires_in * 1000));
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
    const expiresAt = localStorage.getItem('token_expires_at');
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

  // Sync operations
  async sync(lastSyncAt: string, changes: DeltaChange[]): Promise<{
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
    }>;
    last_sync_at: string;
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
      last_sync_at: lastSyncAt,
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
