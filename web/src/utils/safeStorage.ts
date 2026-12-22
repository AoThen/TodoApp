/**
 * 浏览器本地存储的异常安全封装。
 * 隐私模式、存储配额耗尽或禁用 Cookie 时 localStorage 会直接抛异常，
 * 未捕获的异常会让登录/登出/令牌刷新流程中断。
 *
 * 凭据类令牌（access_token/token_expires_at）仅存进程内存：页面脚本无法从
 * sessionStorage 直接读走，刷新后由 HttpOnly refresh cookie 经刷新端点重建；
 * 其余键（user_email 等身份展示数据）仍走存储层。
 */
const sessionKeys = new Set(['access_token', 'refresh_token', 'token_expires_at', 'user_email']);
const memoryKeys = new Set(['access_token', 'token_expires_at']);
const memoryStore = new Map<string, string>();
const store = (key: string) => sessionKeys.has(key) ? sessionStorage : localStorage;

export const safeStorage = {
  get(key: string): string | null {
    if (memoryKeys.has(key)) {
      return memoryStore.get(key) ?? null;
    }
    try {
      return store(key).getItem(key);
    } catch {
      return null;
    }
  },

  set(key: string, value: string): void {
    if (memoryKeys.has(key)) {
      memoryStore.set(key, value);
      // 部署前残留的持久化副本立即清除，避免旧令牌继续留在存储中
      try {
        sessionStorage.removeItem(key);
      } catch {
        // 存储不可用时静默降级
      }
      return;
    }
    try {
      store(key).setItem(key, value);
    } catch {
      // 存储不可用时静默降级：内存态仍可工作，下次请求会重新获取令牌
    }
  },

  remove(key: string): void {
    if (memoryKeys.has(key)) {
      memoryStore.delete(key);
      try {
        sessionStorage.removeItem(key);
      } catch {
        // 同上
      }
      return;
    }
    try {
      store(key).removeItem(key);
    } catch {
      // 同上
    }
  },

  /** 登出时只清理本应用的数据，不误伤同域其他页面写入的会话数据 */
  clearAppSession(): void {
    memoryStore.clear();
    for (const key of ['access_token', 'refresh_token', 'token_expires_at', 'user_email']) {
      this.remove(key);
    }
  },
};
