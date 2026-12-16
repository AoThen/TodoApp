import React, { useState, useEffect, useMemo } from 'react';
import { toast } from 'react-toastify';
import NotificationBell from './notifications/NotificationBell';
import NotificationCenter from './notifications/NotificationCenter';
import { NotificationService } from '../services/notification';
import { websocketService } from '../services/websocket';
import { WSMessage } from '../services/websocket';
import { apiService } from '../services/api';
import { ensureDeviceKey, getOrCreateWebDeviceId } from '../services/deviceKey';

interface NotificationSystemProps {
  token: string;
}

const NotificationSystem: React.FC<NotificationSystemProps> = ({ token }) => {
  const [showNotificationCenter, setShowNotificationCenter] = useState(false);
  const [unreadCount, setUnreadCount] = useState(0);
  const [isInitialized, setIsInitialized] = useState(false);

  const notificationService = useMemo(
    () => new NotificationService(apiService.getClient()),
    // 实例无需随渲染重建：服务对象只是 api 客户端引用
    []
  );

  const fetchUnreadCount = async () => {
    try {
      const response = await notificationService.getUnreadCount();
      setUnreadCount(response.unread_count);
    } catch (err) {
      console.error('Failed to fetch unread count:', err);
    }
  };

  useEffect(() => {
    if (!token) return;

    let cancelled = false;
    // 初始化WebSocket连接
    const initWebSocket = async () => {
      try {
        // 加密实时消息需要本设备自己的密钥；缺失则先完成领取
        try {
          await ensureDeviceKey();
        } catch (keyErr) {
          console.error('Failed to provision device key:', keyErr);
        }
        if (cancelled) return;
        await websocketService.connect(token, true, false, getOrCreateWebDeviceId());

        if (cancelled) return;
        // 注册通知消息处理器
        websocketService.onMessage('notification', handleNotificationMessage);

        setIsInitialized(true);
      } catch (err) {
        console.error('Failed to initialize WebSocket:', err);
      }
    };

    initWebSocket();

    // 初始化时获取未读数量
    fetchUnreadCount();

    // 定期刷新未读数量（每分钟）
    const countInterval = setInterval(fetchUnreadCount, 60000);

    return () => {
      cancelled = true;
      websocketService.offMessage('notification');
      websocketService.disconnect();
      clearInterval(countInterval);
    };
  }, [token]);

  const handleNotificationMessage = (message: WSMessage) => {
    if (message.data) {
      // 更新未读数量
      fetchUnreadCount();

      // 显示 toast 通知
      const title = message.data.title || '新通知';
      const content = message.data.content;
      toast.info(content ? `${title}: ${content}` : title);
    }
  };

  const handleOpenNotificationCenter = () => {
    setShowNotificationCenter(true);
    fetchUnreadCount();
  };

  const handleCloseNotificationCenter = () => {
    setShowNotificationCenter(false);
  };

  return (
    <>
      <NotificationBell
        count={unreadCount}
        onClick={handleOpenNotificationCenter}
      />
      {showNotificationCenter && (
        <>
          <div
            className="notification-overlay"
            onClick={handleCloseNotificationCenter}
          />
          <NotificationCenter
            onClose={handleCloseNotificationCenter}
            onUpdateCount={fetchUnreadCount}
          />
        </>
      )}
    </>
  );
};

export default NotificationSystem;
