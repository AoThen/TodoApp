import { describe, it, expect, vi, afterEach } from 'vitest';
import { makeUniqueId } from './uniqueId';

describe('makeUniqueId', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('有 randomUUID 时（安全上下文）生成唯一 ID', () => {
    const a = makeUniqueId('local');
    const b = makeUniqueId('local');
    expect(a.startsWith('local-')).toBe(true);
    expect(a).not.toBe(b);
  });

  it('缺少 randomUUID 时（http + 局域网 IP 非安全上下文）回退且不重复', () => {
    const originalCrypto = globalThis.crypto;
    vi.stubGlobal('crypto', {});
    try {
      const a = makeUniqueId('local');
      const b = makeUniqueId('local');
      expect(a.startsWith('local-')).toBe(true);
      expect(a).not.toBe(b);
      expect(a).not.toMatch(/-[0-9a-f]{8}-[0-9a-f]{4}-/);
    } finally {
      globalThis.crypto = originalCrypto;
    }
  });
});
