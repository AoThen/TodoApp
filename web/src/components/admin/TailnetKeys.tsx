import React, { useState, useEffect, useCallback } from 'react';
import { adminService, TailnetAuthKey } from '../../services/admin';

/** 密钥脱敏展示：保留首尾各小段，中间以省略号替代（完整值仅录入时可见） */
function maskKey(key: string): string {
  return key.length > 16 ? `${key.slice(0, 8)}…${key.slice(-4)}` : key;
}

/**
 * 内网直连（Tailnet）管理：管理员在 Headscale 线下创建的一次性 pre-auth key
 * 录入池中，Android 配对成功时原子认领下发。服务端不调用 Headscale API。
 */
const TailnetKeys: React.FC = () => {
  const [controlUrl, setControlUrl] = useState('');
  const [pool, setPool] = useState<TailnetAuthKey[]>([]);
  const [newKeysText, setNewKeysText] = useState('');
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [success, setSuccess] = useState<string | null>(null);
  const plainHttpControlUrl = controlUrl.trim().toLowerCase().startsWith('http://');

  const load = useCallback(async () => {
    try {
      const [cfg, poolData] = await Promise.all([
        adminService.getConfig(),
        adminService.getTailnetKeys(),
      ]);
      setControlUrl(cfg['tailnet_control_url'] ?? '');
      setPool(poolData.keys);
    } catch {
      setError('加载内网直连配置失败');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const handleSaveControlUrl = async () => {
    setError(null);
    setSuccess(null);
    try {
      await adminService.setConfig('tailnet_control_url', controlUrl.trim(), 'Headscale 控制面地址');
      setSuccess('控制面地址已保存');
    } catch (err: any) {
      setError(err.response?.data?.error || '保存控制面地址失败');
    }
  };

  const handleAddKeys = async () => {
    const lines = newKeysText.split('\n').map((s) => s.trim()).filter(Boolean);
    if (lines.length === 0) {
      setError('请至少录入一个密钥（每行一个）');
      return;
    }
    setError(null);
    setSuccess(null);
    try {
      const result = await adminService.addTailnetKeys(lines);
      setSuccess(`已录入 ${result.inserted} 条密钥`);
      setNewKeysText('');
      await load();
    } catch (err: any) {
      setError(err.response?.data?.error || '录入密钥失败');
    }
  };

  const handleRelease = async (id: number) => {
    setError(null);
    setSuccess(null);
    try {
      await adminService.releaseTailnetKey(id);
      setSuccess('密钥已释放，可重新下发');
      await load();
    } catch (err: any) {
      setError(err.response?.data?.error || '释放密钥失败');
    }
  };

  const handleDelete = async (id: number) => {
    setError(null);
    setSuccess(null);
    try {
      await adminService.deleteTailnetKey(id);
      setSuccess('密钥已删除');
      await load();
    } catch (err: any) {
      setError(err.response?.data?.error || '删除密钥失败');
    }
  };

  if (loading) {
    return <div className="loading">加载中...</div>;
  }

  return (
    <div>
      <div className="section-header">
        <h2>内网直连（Tailnet）</h2>
      </div>

      {error && <div className="alert alert-error">{error}</div>}
      {success && <div className="alert alert-success">{success}</div>}

      <div className="form-group">
        <label>Headscale 控制面地址</label>
        <input
          type="text"
          value={controlUrl}
          onChange={(e) => setControlUrl(e.target.value)}
          placeholder="https://headscale.example.com"
          aria-label="Headscale 控制面地址"
        />
        <button className="btn btn-primary" onClick={handleSaveControlUrl}>
          保存控制面地址
        </button>
        {plainHttpControlUrl && (
          <p className="description" role="alert" style={{ color: '#b45309' }}>
            警告：控制面地址使用明文 http，节点注册与密钥传输不受加密保护；
            仅建议在可信局域网调试，生产环境请改用 https。
          </p>
        )}
        <p className="description">
          Android 配对时将连同下方一次性密钥一起加密下发；未配置时仅认领不会发生，设备走公网/LAN 直连。
        </p>
      </div>

      <div className="form-group">
        <label>录入一次性密钥（每行一个）</label>
        <textarea
          value={newKeysText}
          onChange={(e) => setNewKeysText(e.target.value)}
          placeholder="每行一个 AuthKey"
          rows={4}
          aria-label="一次性密钥输入"
        />
        <button className="btn btn-primary" onClick={handleAddKeys}>
          录入密钥池
        </button>
        <p className="description">
          在 Headscale 管理界面为每台设备创建一次性 pre-auth key 后粘贴录入；配对时按顺序认领下发，池耗尽后设备降级为普通直连。
        </p>
      </div>

      <div className="config-grid">
        {pool.map((item) => (
          <div key={item.id} className="config-item">
            <h4>{maskKey(item.key_value)}</h4>
            <div className="description">
              {item.status === 'claimed'
                ? `已认领 · 设备 ${item.claimed_by_device_id ?? ''}`
                : '未认领'}
            </div>
            <div style={{ marginTop: '10px' }}>
              {item.status === 'claimed' ? (
                <button
                  className="btn btn-secondary"
                  onClick={() => void handleRelease(item.id)}
                >
                  释放（可重新下发）
                </button>
              ) : (
                <button
                  className="btn btn-secondary"
                  onClick={() => void handleDelete(item.id)}
                >
                  删除
                </button>
              )}
            </div>
          </div>
        ))}
        {pool.length === 0 && (
          <div style={{ gridColumn: '1 / -1', textAlign: 'center', padding: '20px', color: '#666' }}>
            密钥池为空
          </div>
        )}
      </div>
    </div>
  );
};

export default TailnetKeys;
