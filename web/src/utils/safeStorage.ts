/**
 * 浏览器本地存储的异常安全封装。
 * 隐私模式、存储配额耗尽或禁用 Cookie 时 localStorage 会直接抛异常，
 * 未捕获的异常会让登录/登出/令牌刷新流程中断。
 */
const sessionKeys = new Set(['access_token', 'refresh_token', 'token_expires_at', 'user_email']);
const store = (key: string) => sessionKeys.has(key) ? sessionStorage : localStorage;

export const safeStorage = {
  get(key: string): string | null {
    try {
      return store(key).getItem(key);
    } catch {
      return null;
    }
  },

  set(key: string, value: string): void {
    try {
      store(key).setItem(key, value);
    } catch {
      // 存储不可用时静默降级：内存态仍可工作，下次请求会重新获取令牌
    }
  },

  remove(key: string): void {
    try {
      store(key).removeItem(key);
    } catch {
      // 同上
    }
  },

  /** 登出时只清理本应用的数据，不误伤同域其他页面写入的会话数据 */
  clearAppSession(): void {
    for (const key of ['access_token', 'refresh_token', 'token_expires_at', 'user_email']) {
      this.remove(key);
    }
  },
};
