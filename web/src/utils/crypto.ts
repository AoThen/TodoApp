import { accountStorageKey } from './accountScope';

const STORAGE_KEY = 'todoapp_device_key_v2';
const LEGACY_STORAGE_KEY = 'todoapp_device_key';
const DEVICE_KEY_INFO_PREFIX = 'todoapp/device-key-v2';

// 设备密钥优先存 IndexedDB 的不可导出 CryptoKey（页面脚本读不到明文），
// 存量 localStorage hex 在首次加载时一次性迁移后删除；
// crypto.subtle 不可用（非安全上下文，如局域网 http）或 IDB 不可用时降级为既有 hex 存储（行为等价）。
const IDB_NAME = 'todoapp-device-keys';
const IDB_STORE = 'keys';

let cachedKey: CryptoKey | null = null;
let cachedAccountKey: string | null = null;
let loadPromise: Promise<CryptoKey | null> | null = null;
let loadAccountKey: string | null = null;

function subtleAvailable(): boolean {
  return typeof crypto !== 'undefined' && !!crypto.subtle;
}

function getStoredKey(): string | null {
  try {
    const key = localStorage.getItem(accountStorageKey(STORAGE_KEY));
    // 仅接受合法 64 位 hex 的每设备密钥；旧全局密钥/脏数据一律视为未配置
    if (key && /^[0-9a-fA-F]{64}$/.test(key)) {
      return key;
    }
    return null;
  } catch {
    return null;
  }
}

function removeStoredHex(): void {
  try {
    localStorage.removeItem(accountStorageKey(STORAGE_KEY));
    localStorage.removeItem(LEGACY_STORAGE_KEY);
  } catch {
    // 清理失败仅遗留待迁移的 hex，下次加载会再次尝试迁移
  }
}

function openKeyDB(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open(IDB_NAME, 1);
    request.onupgradeneeded = () => {
      const db = request.result;
      if (!db.objectStoreNames.contains(IDB_STORE)) {
        db.createObjectStore(IDB_STORE);
      }
    };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

async function idbReadKey(accountKey: string): Promise<CryptoKey | null> {
  const db = await openKeyDB();
  try {
    return await new Promise<CryptoKey | null>((resolve, reject) => {
      const tx = db.transaction(IDB_STORE, 'readonly');
      const req = tx.objectStore(IDB_STORE).get(accountKey);
      req.onsuccess = () => resolve((req.result as CryptoKey | undefined) ?? null);
      req.onerror = () => reject(req.error);
    });
  } finally {
    db.close();
  }
}

async function idbWriteKey(accountKey: string, key: CryptoKey): Promise<void> {
  const db = await openKeyDB();
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction(IDB_STORE, 'readwrite');
      tx.objectStore(IDB_STORE).put(key, accountKey);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error);
    });
  } finally {
    db.close();
  }
}

async function idbDeleteKey(accountKey: string): Promise<void> {
  const db = await openKeyDB();
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction(IDB_STORE, 'readwrite');
      tx.objectStore(IDB_STORE).delete(accountKey);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error);
    });
  } finally {
    db.close();
  }
}

/**
 * 加载已存设备密钥：优先 IndexedDB；无记录时把存量 localStorage hex 一次性
 * 迁移为不可导出密钥（迁移后删除 hex）。任何环节失败返回 null，交回 hex 降级路径。
 * 账号维度以 accountStorageKey 为键，与既有 hex 存储的账号隔离一致。
 */
async function loadStoredKey(): Promise<CryptoKey | null> {
  const accountKey = accountStorageKey(STORAGE_KEY);
  if (cachedKey && cachedAccountKey === accountKey) return cachedKey;
  if (loadPromise && loadAccountKey === accountKey) return loadPromise;
  loadAccountKey = accountKey;
  loadPromise = (async () => {
    if (!subtleAvailable()) return null;
    try {
      const existing = await idbReadKey(accountKey);
      if (existing) {
        cachedKey = existing;
        cachedAccountKey = accountKey;
        return existing;
      }
      const hex = getStoredKey();
      if (hex) {
        const imported = await getKeyFromHex(hex);
        await idbWriteKey(accountKey, imported);
        removeStoredHex();
        cachedKey = imported;
        cachedAccountKey = accountKey;
        return imported;
      }
      return null;
    } catch {
      return null;
    }
  })();
  // 结算后清掉单飞引用：命中时走 cachedKey 短路，未命中允许下次再次尝试（迁移/瞬时故障可重试）
  const pending = loadPromise;
  void pending.then(() => {
    if (loadPromise === pending) {
      loadPromise = null;
      loadAccountKey = null;
    }
  });
  return pending;
}

async function resolveKey(keyHex?: string): Promise<CryptoKey> {
  if (keyHex) return getKeyFromHex(keyHex);
  const loaded = await loadStoredKey();
  if (loaded) return loaded;
  const hex = getStoredKey();
  if (!hex) {
    throw new Error('Encryption key not configured');
  }
  return getKeyFromHex(hex);
}

export async function setDeviceKey(key: string): Promise<void> {
  try {
    localStorage.removeItem(LEGACY_STORAGE_KEY);
  } catch {
    // 旧版全局密钥清理失败不阻断新密钥保存
  }
  if (subtleAvailable()) {
    try {
      const imported = await getKeyFromHex(key);
      await idbWriteKey(accountStorageKey(STORAGE_KEY), imported);
      cachedKey = imported;
      cachedAccountKey = accountStorageKey(STORAGE_KEY);
      removeStoredHex();
      return;
    } catch (e) {
      console.error('Failed to store device key in IndexedDB, falling back to local storage:', e);
    }
  }
  // 降级到 hex 存储：先清内存缓存，避免 resolveKey 继续用旧密钥加密
  cachedKey = null;
  cachedAccountKey = null;
  try {
    localStorage.setItem(accountStorageKey(STORAGE_KEY), key);
  } catch (e) {
    console.error('Failed to store device key:', e);
  }
}

export async function clearDeviceKey(): Promise<void> {
  cachedKey = null;
  cachedAccountKey = null;
  loadPromise = null;
  loadAccountKey = null;
  removeStoredHex();
  if (subtleAvailable()) {
    try {
      await idbDeleteKey(accountStorageKey(STORAGE_KEY));
    } catch (e) {
      console.error('Failed to clear device key in IndexedDB:', e);
    }
  }
}

async function deriveKey(keyMaterial: ArrayBuffer): Promise<CryptoKey> {
  const key = await crypto.subtle.importKey(
    'raw',
    keyMaterial,
    { name: 'AES-GCM' },
    false,
    ['encrypt', 'decrypt']
  );
  return key;
}

async function getKeyFromHex(hexKey: string): Promise<CryptoKey> {
  const keyBytes = new Uint8Array(hexKey.match(/.{1,2}/g)!.map(byte => parseInt(byte, 16)));
  return deriveKey(keyBytes.buffer);
}

export async function encrypt(plaintext: string, keyHex?: string): Promise<string> {
  const cryptoKey = await resolveKey(keyHex);

  const iv = crypto.getRandomValues(new Uint8Array(12));

  const encoder = new TextEncoder();
  const data = encoder.encode(plaintext);

  const ciphertext = await crypto.subtle.encrypt(
    { name: 'AES-GCM', iv },
    cryptoKey,
    data
  );

  const combined = new Uint8Array(iv.length + ciphertext.byteLength);
  combined.set(iv);
  combined.set(new Uint8Array(ciphertext), iv.length);

  return bytesToBase64(combined);
}

export async function decrypt(encryptedBase64: string, keyHex?: string): Promise<string> {
  const cryptoKey = await resolveKey(keyHex);
  const combined = new Uint8Array(
    atob(encryptedBase64).split('').map(c => c.charCodeAt(0))
  );

  const iv = combined.slice(0, 12);
  const ciphertext = combined.slice(12);

  const decrypted = await crypto.subtle.decrypt(
    { name: 'AES-GCM', iv },
    cryptoKey,
    ciphertext
  );

  const decoder = new TextDecoder();
  return decoder.decode(decrypted);
}

export function generateKey(): string {
  const bytes = new Uint8Array(32);
  crypto.getRandomValues(bytes);
  return Array.from(bytes).map(b => b.toString(16).padStart(2, '0')).join('');
}

export async function isEncryptionConfigured(): Promise<boolean> {
  if (cachedKey && cachedAccountKey === accountStorageKey(STORAGE_KEY)) return true;
  if (getStoredKey()) return true;
  const loaded = await loadStoredKey();
  return !!loaded || !!getStoredKey();
}

// 服务端加密响应为原始字节 nonce(12B) || GCM 密文（非 base64），
// 与请求侧 base64 格式不对称，故单独提供 raw 字节解密入口
export async function decryptRaw(raw: Uint8Array, keyHex?: string): Promise<string> {
  const cryptoKey = await resolveKey(keyHex);
  const iv = raw.slice(0, 12);
  const ciphertext = raw.slice(12);

  const decrypted = await crypto.subtle.decrypt(
    { name: 'AES-GCM', iv },
    cryptoKey,
    ciphertext
  );

  return new TextDecoder().decode(decrypted);
}

// ---------------- ECDH 每设备密钥领取 ----------------

export interface ClientEphemeralKey {
  privateKey: CryptoKey;
  publicKeySpki: ArrayBuffer;
  publicKeyB64: string;
}

/**
 * 字节转 base64：循环逐字节拼接，禁用 spread（String.fromCharCode(...bytes)）——
 * V8 函数参数上限约 65536，加密帧超过该长度（同步大 payload、1MB WS 帧）会直接抛 RangeError。
 */
export function bytesToBase64(bytes: Uint8Array): string {
  let binary = '';
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i]);
  }
  return btoa(binary);
}

function arrayBufferToBase64(buf: ArrayBuffer): string {
  return bytesToBase64(new Uint8Array(buf));
}

function base64ToBytes(b64: string): Uint8Array {
  const binary = atob(b64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes;
}

function concatBytes(...parts: Uint8Array[]): Uint8Array {
  const total = parts.reduce((n, p) => n + p.length, 0);
  const out = new Uint8Array(total);
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.length;
  }
  return out;
}

function bytesToHex(bytes: Uint8Array): string {
  return Array.from(bytes).map(b => b.toString(16).padStart(2, '0')).join('');
}

/** 生成一次性 P-256 客户端密钥对（私钥不可导出） */
export async function generateClientEphemeralKey(): Promise<ClientEphemeralKey> {
  const keyPair = await crypto.subtle.generateKey(
    { name: 'ECDH', namedCurve: 'P-256' },
    false,
    ['deriveBits']
  );
  const spki = await crypto.subtle.exportKey('spki', keyPair.publicKey);
  return {
    privateKey: keyPair.privateKey,
    publicKeySpki: spki,
    publicKeyB64: arrayBufferToBase64(spki),
  };
}

/**
 * 用客户端临时私钥解包服务端下发的每设备密钥。
 * 与 Go 端 WrapDeviceKey 严格对齐：P-256 + HKDF-SHA256 + AES-256-GCM，
 * AAD = clientSPKI || serverSPKI || deviceId || pairingKey。
 */
export async function unwrapDeviceKey(
  clientPrivateKey: CryptoKey,
  clientPublicSpki: ArrayBuffer,
  serverPublicKeyB64: string,
  wrappedKeyB64: string,
  nonceB64: string,
  deviceId: string,
  pairingKey: string
): Promise<string> {
  const clientDer = new Uint8Array(clientPublicSpki);
  const serverDer = base64ToBytes(serverPublicKeyB64);

  const serverPublicKey = await crypto.subtle.importKey(
    'spki',
    serverDer,
    { name: 'ECDH', namedCurve: 'P-256' },
    false,
    []
  );

  const sharedBits = await crypto.subtle.deriveBits(
    { name: 'ECDH', public: serverPublicKey },
    clientPrivateKey,
    256
  );

  const salt = await crypto.subtle.digest('SHA-256', concatBytes(clientDer, serverDer));
  const info = new TextEncoder().encode(`${DEVICE_KEY_INFO_PREFIX}|${deviceId}`);

  const hkdfKey = await crypto.subtle.importKey('raw', sharedBits, 'HKDF', false, ['deriveKey']);
  const kek = await crypto.subtle.deriveKey(
    { name: 'HKDF', hash: 'SHA-256', salt, info },
    hkdfKey,
    { name: 'AES-GCM', length: 256 },
    false,
    ['decrypt']
  );

  const aad = concatBytes(
    clientDer,
    serverDer,
    new TextEncoder().encode(deviceId),
    new TextEncoder().encode(pairingKey)
  );

  const plaintext = await crypto.subtle.decrypt(
    { name: 'AES-GCM', iv: base64ToBytes(nonceB64), additionalData: aad },
    kek,
    base64ToBytes(wrappedKeyB64)
  );

  return bytesToHex(new Uint8Array(plaintext));
}
