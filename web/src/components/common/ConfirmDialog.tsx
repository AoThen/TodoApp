import React from 'react';

interface ConfirmDialogProps {
  title: string;
  message: string;
  confirmText?: string;
  onConfirm: () => void;
  onCancel: () => void;
}

/**
 * 轻量确认对话框：替代浏览器原生 window.confirm（阻塞且样式生硬），
 * 视觉与既有 modal-overlay/modal-content 体系一致
 */
const ConfirmDialog: React.FC<ConfirmDialogProps> = ({ title, message, confirmText = '确定', onConfirm, onCancel }) => {
  return (
    {/* 遮罩点击须阻断冒泡：嵌套在带 onClick={onClose} 的外层 modal-overlay 内时，
        不阻断会连带关闭整个外层弹窗 */}
    <div className="modal-overlay" onClick={e => { e.stopPropagation(); onCancel(); }}>
      <div className="modal-content" onClick={e => e.stopPropagation()}>
        <h3>{title}</h3>
        <p>{message}</p>
        <div className="modal-actions">
          <button className="btn btn-secondary" onClick={onCancel}>取消</button>
          <button className="btn btn-danger" onClick={onConfirm}>{confirmText}</button>
        </div>
      </div>
    </div>
  );
};

export default ConfirmDialog;
