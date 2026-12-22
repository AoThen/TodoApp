import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { safeStorage } from '../utils/safeStorage';
import { websocketService, WSMessage } from './websocket';

// jsdom 的 Blob 未实现 arrayBuffer，测试环境补齐（浏览器原生支持）
if (typeof Blob !== 'undefined' && !Blob.prototype.arrayBuffer) {
  Blob.prototype.arrayBuffer = function (): Promise<ArrayBuffer> {
    return new Promise((resolve, reject) => {
      const fr = new FileReader();
      fr.onload = () => resolve(fr.result as ArrayBuffer);
      fr.onerror = () => reject(fr.error);
      fr.readAsArrayBuffer(this);
    });
  };
}

vi.mock('../utils/crypto', () => ({
  encrypt: vi.fn(async (plain: string) => btoa('enc:' + plain)),
  decrypt: vi.fn(async (b64: string) => atob(b64).replace(/^enc:/, '')),
  // websocket.ts 解密入帧用的字节编码 helper：测试帧很小，spread 无 65k 上限问题
  bytesToBase64: (bytes: Uint8Array) => btoa(String.fromCharCode(...Array.from(bytes))),
}));

class MockWebSocket {
  static OPEN = 1;
  static CONNECTING = 0;
  static CLOSING = 2;
  static CLOSED = 3;
  static instances: MockWebSocket[] = [];

  url: string;
  protocols: string[];
  readyState = MockWebSocket.OPEN;
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: unknown }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: ((e: unknown) => void) | null = null;
  sent: unknown[] = [];

  constructor(url: string, protocols?: string[]) {
    this.url = url;
    this.protocols = protocols || [];
    MockWebSocket.instances.push(this);
  }

  send(data: unknown) {
    this.sent.push(data);
  }

  close() {
    if (this.readyState === MockWebSocket.CLOSED) return;
    this.readyState = MockWebSocket.CLOSED;
    this.onclose?.();
  }

  // 测试辅助：模拟服务端下发 Blob 帧
  emitBlobMessage(plain: string) {
    const bytes = new TextEncoder().encode(plain);
    this.onmessage?.({ data: new Blob([bytes]) });
  }
}

beforeEach(() => {
  MockWebSocket.instances = [];
  vi.stubGlobal('WebSocket', MockWebSocket);
});

afterEach(() => {
  websocketService.disconnect();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function flushAsync(times = 5) {
  for (let i = 0; i < times; i++) {
    await Promise.resolve();
    if (vi.isFakeTimers()) {
      await vi.advanceTimersByTimeAsync(0);
    } else {
      await new Promise(r => setTimeout(r, 0));
    }
  }
}

describe('websocketService', () => {
  it('connect 建立 WebSocket 连接，URL 零凭证（令牌随首条握手送达）', async () => {
    await websocketService.connect('tok-1', true);
    const ws = MockWebSocket.instances[0];
    expect(ws.url).toBe('ws://localhost:3000/ws');

    // 触发 onopen 发送握手，令牌与设备标识随握手消息送达而非 URL
    ws.onopen?.();
    await new Promise(r => setTimeout(r, 120));
    const hs = ws.sent.find(f => typeof f === 'string' && (f as string).includes('"type":"handshake"'));
    expect(hs).toBeTruthy();
    expect(JSON.parse(hs as string).token).toBe('tok-1');
  });

  it('重复 connect 先断开旧连接，避免两个 socket 并存', async () => {
    await websocketService.connect('tok-old', true);
    const first = MockWebSocket.instances[0];
    expect(first.readyState).toBe(MockWebSocket.OPEN);

    await websocketService.connect('tok-new', true);
    const second = MockWebSocket.instances[1];
    expect(first.readyState).toBe(MockWebSocket.CLOSED);
    // URL 不再携带令牌，二次连接地址同为干净 /ws
    expect(second.url).toBe('ws://localhost:3000/ws');
  });

  it('URL 不携带任何凭证（加密协商随握手）', async () => {
    await websocketService.connect('tok-2', false);
    const ws = MockWebSocket.instances[0];
    expect(ws.url).toBe('ws://localhost:3000/ws');
  });

  it('onopen 后发送握手，收到匹配握手响应后进入就绪', async () => {
    await websocketService.connect('tok-3', true);
    const ws = MockWebSocket.instances[0];

    ws.onopen?.();
    // 握手在就绪前每 100ms 重试；等待握手响应处理后发出（真实定时器，避开 jsdom Blob 的内部定时器）
    await new Promise(r => setTimeout(r, 250));
    ws.emitBlobMessage(JSON.stringify({ type: 'handshake', encryption_enabled: true, timestamp: 't' }));
    await flushAsync();
    await new Promise(r => setTimeout(r, 250));

    expect(websocketService.isConnected()).toBe(true);
    const sentHandshake = ws.sent.some(
      frame => typeof frame === 'string' && frame.includes('"type":"handshake"')
    );
    expect(sentHandshake).toBe(true);
  });

  it('握手加密协商失败时关闭连接', async () => {
    await websocketService.connect('tok-4', true);
    const ws = MockWebSocket.instances[0];
    const closeSpy = vi.spyOn(ws, 'close');

    ws.onopen?.();
    ws.emitBlobMessage(JSON.stringify({ type: 'handshake', encryption_enabled: false, timestamp: 't' }));
    await flushAsync();
    await new Promise(r => setTimeout(r, 50));

    expect(closeSpy).toHaveBeenCalled();
  });

  it('加密模式下无握手响应，重试 10 次后超时关闭', async () => {
    vi.useFakeTimers();
    await websocketService.connect('tok-hs', true);
    const ws = MockWebSocket.instances[0];
    const closeSpy = vi.spyOn(ws, 'close');

    ws.onopen?.();
    await flushAsync();

    // 不下发任何握手响应：每 500ms 重试一次，累计 10 次后判定超时并关闭
    await vi.advanceTimersByTimeAsync(5000);

    const handshakeSends = ws.sent.filter(
      frame => typeof frame === 'string' && frame.includes('"type":"handshake"')
    ).length;
    expect(handshakeSends).toBe(10);
    expect(closeSpy).toHaveBeenCalled();
  });

  it('Blob 消息解密后分发给对应 handler', async () => {
    await websocketService.connect('tok-5', true);
    const ws = MockWebSocket.instances[0];
    const handler = vi.fn();
    websocketService.onMessage('notification', handler);

    ws.onopen?.();
    const msg: WSMessage = { type: 'notification', data: { title: 'hi' }, timestamp: 't' };
    ws.emitBlobMessage(JSON.stringify(msg));
    await flushAsync();
    await new Promise(r => setTimeout(r, 50));

    expect(handler).toHaveBeenCalledTimes(1);
    expect(handler.mock.calls[0][0].data).toEqual({ title: 'hi' });
    websocketService.offMessage('notification');
  });

  it('pong 与 error 消息不触发业务 handler', async () => {
    await websocketService.connect('tok-6', true);
    const ws = MockWebSocket.instances[0];
    const handler = vi.fn();
    websocketService.onMessage('notification', handler);

    ws.onopen?.();
    ws.emitBlobMessage(JSON.stringify({ type: 'pong', timestamp: 't' }));
    ws.emitBlobMessage(JSON.stringify({ type: 'error', error: 'boom', timestamp: 't' }));
    await flushAsync();

    expect(handler).not.toHaveBeenCalled();
  });

  it('onopen 后按周期发送 ping 心跳', async () => {
    vi.useFakeTimers();
    await websocketService.connect('tok-ping', false);
    const ws = MockWebSocket.instances[0];
    ws.onopen?.();
    await flushAsync();
    ws.sent.length = 0;

    await vi.advanceTimersByTimeAsync(30000);
    const payloads = ws.sent.map(s => JSON.parse(new TextDecoder().decode(s as ArrayBuffer)));
    expect(payloads.some(p => p.type === 'ping')).toBe(true);
  });

  it('断开后按指数退避重连（2^n * 1000ms），最多 5 次', async () => {
    vi.useFakeTimers();
    await websocketService.connect('tok-7', true);
    await flushAsync();

    // 第一次断开 → 2s 后重连
    MockWebSocket.instances[0].onclose?.();
    await vi.advanceTimersByTimeAsync(2000);
    expect(MockWebSocket.instances).toHaveLength(2);

    // 第二次断开 → 4s 后重连
    MockWebSocket.instances[1].onclose?.();
    await vi.advanceTimersByTimeAsync(4000);
    expect(MockWebSocket.instances).toHaveLength(3);

    // 连续断开至超过上限（共 5 次重连）
    MockWebSocket.instances[2].onclose?.();
    await vi.advanceTimersByTimeAsync(8000);
    MockWebSocket.instances[3].onclose?.();
    await vi.advanceTimersByTimeAsync(16000);
    MockWebSocket.instances[4].onclose?.();
    await vi.advanceTimersByTimeAsync(32000);
    expect(MockWebSocket.instances).toHaveLength(6);

    // 第 6 次断开不再重连
    MockWebSocket.instances[5].onclose?.();
    await vi.advanceTimersByTimeAsync(60000);
    expect(MockWebSocket.instances).toHaveLength(6);
  });

  it('disconnect 后不再自动重连', async () => {
    vi.useFakeTimers();
    await websocketService.connect('tok-8', true);
    await flushAsync();

    const before = MockWebSocket.instances.length;
    websocketService.disconnect();
    await vi.advanceTimersByTimeAsync(10000);
    expect(MockWebSocket.instances.length).toBe(before);
    expect(websocketService.isConnected()).toBe(false);
  });

  it('重连时读取最新 access_token（断线期间令牌已刷新）', async () => {
    vi.useFakeTimers();
    await websocketService.connect('tok-old', true);
    await flushAsync();

    // 模拟断线期间 access_token 已被刷新
    safeStorage.set('access_token', 'tok-new');
    MockWebSocket.instances[0].onclose?.();
    await vi.advanceTimersByTimeAsync(2000);

    expect(MockWebSocket.instances).toHaveLength(2);
    // URL 零凭证：重连地址仍为干净 /ws，刷新后的令牌随首条握手送达
    expect(MockWebSocket.instances[1].url).toBe('ws://localhost:3000/ws');
    MockWebSocket.instances[1].onopen?.();
    await vi.advanceTimersByTimeAsync(100);
    const hs = MockWebSocket.instances[1].sent.find(
      f => typeof f === 'string' && (f as string).includes('"type":"handshake"')
    );
    expect(JSON.parse(hs as string).token).toBe('tok-new');

    safeStorage.remove('access_token');
  });

  it('字符串帧不走解密路径，直接解析并分发', async () => {
    await websocketService.connect('tok-str', false);
    const ws = MockWebSocket.instances[0];
    const handler = vi.fn();
    websocketService.onMessage('notification', handler);

    ws.onopen?.();
    ws.onmessage?.({ data: JSON.stringify({ type: 'notification', data: { t: 1 }, timestamp: 'now' }) });
    await flushAsync();

    expect(handler).toHaveBeenCalledTimes(1);
    expect(handler.mock.calls[0][0].data).toEqual({ t: 1 });
    websocketService.offMessage('notification');
  });

  it('加密模式握手未完成时拒绝发送普通消息', async () => {
    await websocketService.connect('tok-gate', true);
    const ws = MockWebSocket.instances[0];
    ws.onopen?.();
    // 不下发握手响应：ready 保持 false，普通消息必须被拒绝
    await flushAsync();

    const send = (websocketService as unknown as { send(m: unknown): Promise<void> }).send;
    await expect(send.call(websocketService, { type: 'notification' })).rejects.toThrow('handshake not ready');
  });

  it('WebSocket 构造抛错时进入重连调度', async () => {
    vi.useFakeTimers();
    class Throwing extends MockWebSocket {
      constructor(url: string, protocols?: string[]) {
        super(url, protocols);
        throw new Error('ctor fail');
      }
    }
    vi.stubGlobal('WebSocket', Throwing);

    await websocketService.connect('tok-ctor', false);
    await vi.advanceTimersByTimeAsync(2000);
    // 首次构造失败被捕获并调度 2s 后重连；重连再次构造仍失败（继续排程）
    expect(MockWebSocket.instances).toHaveLength(2);
  });

  it('连接非 OPEN 状态时心跳不发送', async () => {
    vi.useFakeTimers();
    await websocketService.connect('tok-ping-guard', false);
    const ws = MockWebSocket.instances[0];
    ws.onopen?.();
    await flushAsync();
    ws.sent.length = 0;

    // 仅把状态改为 CLOSED（不触发 onclose），心跳守卫必须跳过发送
    ws.readyState = MockWebSocket.CLOSED;
    await vi.advanceTimersByTimeAsync(30000);
    expect(ws.sent).toHaveLength(0);
  });

  it('ArrayBuffer 帧与 Blob 帧同样可解密分发', async () => {
    await websocketService.connect('tok-ab', true);
    const ws = MockWebSocket.instances[0];
    const handler = vi.fn();
    websocketService.onMessage('notification', handler);

    ws.onopen?.();
    await new Promise(r => setTimeout(r, 250));
    ws.emitBlobMessage(JSON.stringify({ type: 'handshake', encryption_enabled: true, timestamp: 't' }));
    await flushAsync();
    await new Promise(r => setTimeout(r, 250));
    expect(websocketService.isConnected()).toBe(true);

    const msg = JSON.stringify({ type: 'notification', data: { x: 1 }, timestamp: 't' });
    ws.onmessage?.({ data: new TextEncoder().encode(msg).buffer } as never);
    await flushAsync();

    expect(handler).toHaveBeenCalledTimes(1);
    expect(handler.mock.calls[0][0].data).toEqual({ x: 1 });
    websocketService.offMessage('notification');
  });

  it('重连耗尽后 online 事件触发 tryResume 恢复连接', async () => {
    vi.useFakeTimers();
    safeStorage.set('access_token', 'tok-resume');
    try {
      await websocketService.connect('tok-resume', true);
      await flushAsync();

      // 连续断开直至耗尽（5 次退避重连）
      for (let i = 0; i < 5; i++) {
        MockWebSocket.instances[i].onclose?.();
        await vi.advanceTimersByTimeAsync(Math.pow(2, i + 1) * 1000);
      }
      MockWebSocket.instances[5].onclose?.();
      await vi.advanceTimersByTimeAsync(100000);
      expect(MockWebSocket.instances).toHaveLength(6);
      expect(websocketService.isReconnectExhausted()).toBe(true);

      // 弱网恢复：online 事件驱动 tryResume 重建连接
      window.dispatchEvent(new Event('online'));
      await vi.advanceTimersByTimeAsync(10);
      expect(MockWebSocket.instances).toHaveLength(7);
      expect(websocketService.isReconnectExhausted()).toBe(false);
    } finally {
      safeStorage.remove('access_token');
      vi.useRealTimers();
    }
  });

  it('重连耗尽且无可用令牌时 online 事件不恢复', async () => {
    vi.useFakeTimers();
    safeStorage.set('access_token', 'tok-notoken');
    try {
      await websocketService.connect('tok-notoken', true);
      await flushAsync();

      // 连续断开直至耗尽（5 次退避重连）
      for (let i = 0; i < 5; i++) {
        MockWebSocket.instances[i].onclose?.();
        await vi.advanceTimersByTimeAsync(Math.pow(2, i + 1) * 1000);
      }
      MockWebSocket.instances[5].onclose?.();
      await vi.advanceTimersByTimeAsync(100000);
      expect(websocketService.isReconnectExhausted()).toBe(true);

      // 令牌被清（登出后存储清空 + 内存令牌失效）：online 不应无力地重建连接
      safeStorage.remove('access_token');
      localStorage.removeItem('access_token');
      (websocketService as unknown as { token: string }).token = '';

      window.dispatchEvent(new Event('online'));
      await vi.advanceTimersByTimeAsync(10);
      expect(MockWebSocket.instances).toHaveLength(6);
    } finally {
      safeStorage.remove('access_token');
      vi.useRealTimers();
    }
  });

  it('主动 disconnect 后 online 事件不触发自动恢复', async () => {
    await websocketService.connect('tok-manual-close', false);
    websocketService.disconnect();
    expect(MockWebSocket.instances).toHaveLength(1);

    window.dispatchEvent(new Event('online'));
    window.dispatchEvent(new Event('visibilitychange'));
    expect(MockWebSocket.instances).toHaveLength(1);
    expect(websocketService.isConnected()).toBe(false);
  });
});
