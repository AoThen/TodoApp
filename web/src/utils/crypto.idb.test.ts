import 'fake-indexeddb/auto';
import { describe, it, expect, beforeEach, beforeAll, vi } from 'vitest';
import { webcrypto } from 'node:crypto';
import { accountStorageKey } from './accountScope';

const KEY_HEX = 'b'.repeat(64);
const SCOPED_KEY = accountStorageKey('todoapp_device_key_v2');

// CI(Node20) 的 jsdom 环境下 crypto.subtle 与 Uint8Array 跨 realm，统一注入 Node webcrypto
beforeAll(() => {
  vi.stubGlobal('crypto', webcrypto);
});

/** 模块重置（模拟页面刷新冷加载），不触碰已存密钥 */
async function reloadCrypto() {
  vi.resetModules();
  return import('./crypto');
}

/** 模块重置并清干净两处存储（每个用例的起点） */
async function loadFreshCrypto() {
  const mod = await import('./crypto');
  await mod.clearDeviceKey();
  localStorage.clear();
  return mod;
}

describe('设备密钥 IndexedDB 存储（不可导出密钥）', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it('setDeviceKey 存入 IndexedDB 而非 localStorage 明文 hex', async () => {
    vi.resetModules();
    const mod = await loadFreshCrypto();
    await mod.setDeviceKey(KEY_HEX);
    expect(localStorage.getItem(SCOPED_KEY)).toBeNull();
    expect(await mod.isEncryptionConfigured()).toBe(true);
    const ct = await mod.encrypt('idb key works');
    expect(await mod.decrypt(ct)).toBe('idb key works');
  });

  it('冷加载（模块重置）后从 IndexedDB 直接恢复密钥', async () => {
    vi.resetModules();
    const first = await loadFreshCrypto();
    await first.setDeviceKey(KEY_HEX);

    const second = await reloadCrypto();
    expect(await second.isEncryptionConfigured()).toBe(true);
    // 密文由上一实例加密，第二实例解密须一致（同一把密钥落入 IDB）
    const ct = await first.encrypt('persist me');
    expect(await second.decrypt(ct)).toBe('persist me');
  });

  it('存量 localStorage hex 首次加载一次性迁移后删除明文', async () => {
    vi.resetModules();
    const mod = await loadFreshCrypto();
    localStorage.setItem(SCOPED_KEY, KEY_HEX);
    const ct = await mod.encrypt('migrate me');
    expect(await mod.decrypt(ct)).toBe('migrate me');
    expect(localStorage.getItem(SCOPED_KEY)).toBeNull();
    expect(await mod.isEncryptionConfigured()).toBe(true);
  });

  it('clearDeviceKey 清除 IndexedDB 记录', async () => {
    vi.resetModules();
    const mod = await loadFreshCrypto();
    await mod.setDeviceKey(KEY_HEX);
    await mod.clearDeviceKey();
    expect(await mod.isEncryptionConfigured()).toBe(false);
    await expect(mod.encrypt('x')).rejects.toThrow('Encryption key not configured');
  });

  it('首次加载未命中后再次触发仍可迁移存量 hex（单飞结算后可重试）', async () => {
    vi.resetModules();
    const mod = await loadFreshCrypto();
    // 首次探测无密钥（单飞结算为 null）
    expect(await mod.isEncryptionConfigured()).toBe(false);
    // 此后播种 hex：再次使用应触发迁移并删除明文
    localStorage.setItem(SCOPED_KEY, KEY_HEX);
    const ct = await mod.encrypt('retry works');
    expect(await mod.decrypt(ct)).toBe('retry works');
    expect(localStorage.getItem(SCOPED_KEY)).toBeNull();
  });
});
