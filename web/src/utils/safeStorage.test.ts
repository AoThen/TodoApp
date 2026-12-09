import { describe, it, expect, vi, afterEach } from 'vitest';
import { safeStorage } from './safeStorage';

const originalGet = Storage.prototype.getItem;
const originalSet = Storage.prototype.setItem;
const originalRemove = Storage.prototype.removeItem;

afterEach(() => {
  Storage.prototype.getItem = originalGet;
  Storage.prototype.setItem = originalSet;
  Storage.prototype.removeItem = originalRemove;
  localStorage.clear();
});

describe('safeStorage', () => {
  it('存储不可用时读写不抛异常', () => {
    Storage.prototype.getItem = () => { throw new Error('denied'); };
    Storage.prototype.setItem = () => { throw new Error('quota'); };
    Storage.prototype.removeItem = () => { throw new Error('denied'); };

    expect(() => {
      expect(safeStorage.get('access_token')).toBeNull();
      safeStorage.set('access_token', 'x');
      safeStorage.remove('access_token');
      safeStorage.clearAppSession();
    }).not.toThrow();
  });

  it('正常读写与清理应用会话数据', () => {
    safeStorage.set('access_token', 'a');
    safeStorage.set('refresh_token', 'r');
    safeStorage.set('token_expires_at', '123');
    safeStorage.set('other_app_key', 'keep');

    expect(safeStorage.get('access_token')).toBe('a');
    safeStorage.clearAppSession();

    expect(safeStorage.get('access_token')).toBeNull();
    expect(safeStorage.get('refresh_token')).toBeNull();
    expect(safeStorage.get('token_expires_at')).toBeNull();
    // 不清同域其他应用的数据
    expect(localStorage.getItem('other_app_key')).toBe('keep');
  });
});
