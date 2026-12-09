/**
 * 生成本地唯一 ID。
 * crypto.randomUUID 仅存在于安全上下文（https / localhost）；
 * http + 局域网 IP 访问时不可用，直接调用会抛错阻断建任务/入队。
 */
export function makeUniqueId(prefix: string): string {
  let random: string;
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    random = crypto.randomUUID();
  } else {
    random = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
  }
  return `${prefix}-${random}`;
}
