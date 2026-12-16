import { describe, it, expect } from 'vitest';
import {
  setAccountScope,
  getAccountRevision,
  accountStorageKey,
  getVerifiedUserId,
  tokenUserId,
} from './accountScope';

function makeToken(sub: unknown): string {
  const payload = btoa(encodeURIComponent(JSON.stringify({ sub })));
  return `h.${payload}.s`;
}

describe('accountScope', () => {
  it('revision 随作用域变更单调递增', () => {
    const r1 = getAccountRevision();
    setAccountScope('account-1', '1');
    const r2 = getAccountRevision();
    setAccountScope(null);
    const r3 = getAccountRevision();
    expect(r2).toBeGreaterThan(r1);
    expect(r3).toBeGreaterThan(r2);
    setAccountScope(null);
  });

  it('storage key 在作用域内带命名空间，作用域外保持原名', () => {
    setAccountScope('account-9', '9');
    expect(accountStorageKey('k')).toBe('k:account-9');
    setAccountScope(null);
    expect(accountStorageKey('k')).toBe('k');
  });

  it('getVerifiedUserId 返回最近一次确认的账号，清空作用域后为 null', () => {
    setAccountScope('account-7', '7');
    expect(getVerifiedUserId()).toBe('7');
    setAccountScope(null);
    expect(getVerifiedUserId()).toBeNull();
  });

  it('tokenUserId 解析字符串 sub；非字符串或缺失时返回 null', () => {
    expect(tokenUserId(makeToken('42'))).toBe('42');
    expect(tokenUserId(makeToken(42))).toBeNull();
    expect(tokenUserId(makeToken(null))).toBeNull();
  });

  it('tokenUserId 对非 JWT 形态或非法 payload 返回 null', () => {
    expect(tokenUserId('not-a-jwt')).toBeNull();
    expect(tokenUserId('a.b.c.d')).toBeNull();
  });
});
