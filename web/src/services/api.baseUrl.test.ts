import { describe, it, expect, vi } from 'vitest';

const { mockCreate } = vi.hoisted(() => {
  const client: any = vi.fn();
  client.get = vi.fn();
  client.post = vi.fn();
  client.patch = vi.fn();
  client.delete = vi.fn();
  client.interceptors = { request: { use: vi.fn() }, response: { use: vi.fn() } };
  return { mockCreate: vi.fn(() => client) };
});

vi.mock('axios', () => ({ default: { create: mockCreate } }));

describe('apiService baseURL', () => {
  it('配置 VITE_API_URL 时以其作为 axios baseURL', async () => {
    vi.resetModules();
    vi.stubEnv('VITE_API_URL', 'https://api.example.com/api/v1');
    try {
      await import('./api');
      expect(mockCreate).toHaveBeenCalledWith(
        expect.objectContaining({ baseURL: 'https://api.example.com/api/v1' })
      );
    } finally {
      vi.unstubAllEnvs();
    }
  });
});
