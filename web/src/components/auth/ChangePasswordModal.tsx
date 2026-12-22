import React, { useState } from 'react';
import { apiService } from '../../services/api';

interface ChangePasswordModalProps {
  /** 完成改密后的新访问令牌（旧令牌已失效，调用方须刷新会话令牌） */
  onCompleted: (newAccessToken: string) => void;
}

/**
 * 强制改密弹层：管理员建号/重置密码后置位 must_change_password，
 * 登录成功或会话恢复时不可关闭，直至改密成功换取新令牌。
 */
const ChangePasswordModal: React.FC<ChangePasswordModalProps> = ({ onCompleted }) => {
  const [oldPassword, setOldPassword] = useState('');
  const [newPassword, setNewPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [error, setError] = useState('');
  const [submitting, setSubmitting] = useState(false);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (newPassword !== confirmPassword) {
      setError('两次输入的新密码不一致');
      return;
    }
    setSubmitting(true);
    setError('');
    try {
      const result = await apiService.changePassword(oldPassword, newPassword);
      onCompleted(result.access_token);
    } catch (err: unknown) {
      const status = (err as { response?: { status?: number; data?: { error?: string } } }).response;
      if (status?.status === 400 && status.data?.error) {
        setError(status.data.error);
      } else {
        console.error('Change password failed:', err);
        setError('修改密码失败，请重试');
      }
      setSubmitting(false);
    }
  };

  return (
    <div className="modal-overlay" role="dialog" aria-modal="true" aria-label="修改密码">
      <div className="modal-content">
        <h3>修改密码</h3>
        <p>账号密码已被管理员更新，请设置新密码后继续使用。</p>
        <form onSubmit={handleSubmit}>
          <input
            type="password"
            value={oldPassword}
            onChange={(e) => setOldPassword(e.target.value)}
            placeholder="当前密码"
            autoFocus
            required
          />
          <input
            type="password"
            value={newPassword}
            onChange={(e) => setNewPassword(e.target.value)}
            placeholder="新密码"
            required
            minLength={8}
          />
          <input
            type="password"
            value={confirmPassword}
            onChange={(e) => setConfirmPassword(e.target.value)}
            placeholder="确认新密码"
            required
          />
          {error && (
            <p className="login-error" role="alert">{error}</p>
          )}
          <div className="modal-actions">
            <button type="submit" className="btn btn-danger" disabled={submitting}>
              {submitting ? '提交中...' : '修改密码'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
};

export default ChangePasswordModal;
