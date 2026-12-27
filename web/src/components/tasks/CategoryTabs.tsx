import React, { memo } from 'react';
import { Category } from '../../services/indexedDB';

export interface CategoryTabsProps {
  categories: Category[];
  /** 当前选中：'' = 全部；'0' = 未分类；其余为分类 ID 字符串 */
  active: string;
  onChange: (value: string) => void;
  /** 打开分类管理弹窗（离线时禁用） */
  onManage: () => void;
  manageable: boolean;
}

// 分类 Tab 栏：全部 / 未分类 / 各自定义分类（横滚，行尾固定管理入口）。
// 选中态用分类色高亮；分类缓存查不到的旧 category_id 由调用方兜底为"未分类"
const CategoryTabs: React.FC<CategoryTabsProps> = memo(({ categories, active, onChange, onManage, manageable }) => {
  return (
    <div className="category-tabs-row">
      <div className="category-tabs">
        <button
          type="button"
          className={`category-tab ${active === '' ? 'active' : ''}`}
          onClick={() => onChange('')}
        >
          全部
        </button>
        <button
          type="button"
          className={`category-tab ${active === '0' ? 'active' : ''}`}
          onClick={() => onChange('0')}
        >
          未分类
        </button>
        {categories.map((c) => (
          <button
            key={c.id}
            type="button"
            className={`category-tab ${active === String(c.id) ? 'active' : ''}`}
            style={active === String(c.id) ? { background: c.color, borderColor: c.color } : undefined}
            onClick={() => onChange(String(c.id))}
          >
            <span className="category-dot" style={{ background: c.color }} aria-hidden="true" />
            {c.name}
          </button>
        ))}
      </div>
      <button
        type="button"
        className="category-manage-btn"
        onClick={onManage}
        disabled={!manageable}
        title={manageable ? '管理分类' : '在线后可管理分类'}
      >
        管理
      </button>
    </div>
  );
});

CategoryTabs.displayName = 'CategoryTabs';

export default CategoryTabs;
