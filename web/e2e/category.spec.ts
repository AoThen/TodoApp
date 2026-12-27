import { test, expect, Page } from '@playwright/test';

// 任务分类 E2E：默认分类、管理弹层（新增/重名/重命名/删除）、分类 Tab 过滤、
// 删除分类后任务归"未分类"、刷新后分类保持
// 依赖后端已用 INITIAL_ADMIN_EMAIL/INITIAL_ADMIN_PASSWORD 种子化管理员账户

const ADMIN_EMAIL = process.env.E2E_ADMIN_EMAIL || 'admin@e2e.local';
const ADMIN_PASSWORD = process.env.E2E_ADMIN_PASSWORD || 'E2eAdmin@2026';

async function login(page: Page) {
  await page.goto('/');
  await expect(page.locator('input[name="email"]')).toBeVisible();
  await page.fill('input[name="email"]', ADMIN_EMAIL);
  await page.fill('input[name="password"]', ADMIN_PASSWORD);
  await page.click('button:has-text("Login")');
  await expect(page.locator('input[placeholder="输入新任务..."]')).toBeVisible({ timeout: 15_000 });
}

async function manualSync(page: Page) {
  const syncDone = page.waitForResponse(
    (r) => r.url().includes('/api/v1/sync') && r.status() === 200,
    { timeout: 15_000 },
  );
  await page.click('button:has-text("立即同步")');
  await syncDone;
  await expect(page.locator('button:has-text("同步中...")')).toHaveCount(0, { timeout: 15_000 });
}

async function addCategory(page: Page, name: string) {
  await page.fill('.category-add input', name);
  await page.click('.category-add button[type="submit"]');
  await expect(page.locator('.category-item', { hasText: name })).toBeVisible({ timeout: 15_000 });
}

async function deleteTaskViaUI(page: Page, title: string) {
  const item = page.locator('.task-item', { hasText: title });
  await item.locator('.delete-btn').click();
  await page.locator('.modal-content .btn-danger').click();
  await expect(item).toHaveCount(0, { timeout: 15_000 });
}

test.describe('任务分类', () => {
  test.setTimeout(60_000);

  test('默认分类与服务端分类管理：新增/重名报错/重命名/删除', async ({ page }) => {
    await login(page);

    // 新用户预置 3 个默认分类
    await expect(page.getByRole('button', { name: '工作', exact: true })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole('button', { name: '生活', exact: true })).toBeVisible();
    await expect(page.getByRole('button', { name: '其他', exact: true })).toBeVisible();

    await page.click('.category-manage-btn');
    await expect(page.locator('.category-manager')).toBeVisible();

    // 新增分类
    const unique = `C-${Date.now()}`;
    await addCategory(page, unique);
    await expect(page.getByRole('button', { name: unique, exact: true })).toBeVisible();

    // 重名：展示服务端错误消息，列表不变
    await page.fill('.category-add input', unique);
    await page.click('.category-add button[type="submit"]');
    await expect(page.locator('.category-form-error')).toContainText('分类已存在', { timeout: 15_000 });

    // 行内重命名
    const renamed = `${unique}-改`;
    const item = page.locator('.category-item', { hasText: unique });
    await item.getByRole('button', { name: '重命名', exact: true }).click();
    await page.locator('.category-rename-input').fill(renamed);
    await page.locator('.category-item').getByRole('button', { name: '保存', exact: true }).click();
    await expect(page.locator('.category-item', { hasText: renamed })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole('button', { name: renamed, exact: true })).toBeVisible();

    // 删除分类：二次确认后从列表与 Tab 消失
    await page
      .locator('.category-item', { hasText: renamed })
      .getByRole('button', { name: '删除', exact: true })
      .click();
    await expect(page.locator('.category-delete-hint')).toContainText('未分类');
    await page
      .locator('.category-item', { hasText: renamed })
      .getByRole('button', { name: '确认删除', exact: true })
      .click();
    await expect(page.locator('.category-item', { hasText: renamed })).toHaveCount(0, { timeout: 15_000 });
    await expect(page.getByRole('button', { name: renamed, exact: true })).toHaveCount(0);

    await page.click('.category-manager-close');
    await expect(page.locator('.category-manager')).not.toBeVisible();
  });

  test('任务按分类 Tab 过滤，删除分类后任务归未分类', async ({ page }) => {
    await login(page);

    // 建一个专用分类
    const catName = `F-${Date.now()}`;
    await page.click('.category-manage-btn');
    await addCategory(page, catName);
    await page.click('.category-manager-close');

    // 任务 A：挂专用分类；任务 B：未分类（标题互不包含，避免 hasText 子串串扰）
    const titleA = `选中分类任务-${Date.now()}`;
    const titleB = `落到未分类-${Date.now()}`;
    await page.fill('input[placeholder="输入新任务..."]', titleA);
    await page.selectOption('.task-form-category', { label: catName });
    await page.click('button.add-task-btn');
    const itemA = page.locator('.task-item', { hasText: titleA });
    await expect(itemA).toBeVisible({ timeout: 15_000 });

    await page.fill('input[placeholder="输入新任务..."]', titleB);
    await page.selectOption('.task-form-category', { label: '未分类' });
    await page.click('button.add-task-btn');
    const itemB = page.locator('.task-item', { hasText: titleB });
    await expect(itemB).toBeVisible({ timeout: 15_000 });

    // 推送新增到服务端，后续 Tab 过滤走服务端查询
    await manualSync(page);

    // 切到专用分类 Tab：只看到任务 A
    await page.getByRole('button', { name: catName, exact: true }).click();
    await expect(itemA).toBeVisible({ timeout: 15_000 });
    await expect(itemB).toHaveCount(0, { timeout: 15_000 });

    // 切到未分类 Tab：只看到任务 B
    await page.getByRole('button', { name: '未分类', exact: true }).click();
    await expect(itemB).toBeVisible({ timeout: 15_000 });
    await expect(itemA).toHaveCount(0, { timeout: 15_000 });

    // 删除分类：任务 A 归未分类（当前就在未分类 Tab，应直接出现）
    await page.click('.category-manage-btn');
    await page
      .locator('.category-item', { hasText: catName })
      .getByRole('button', { name: '删除', exact: true })
      .click();
    await page
      .locator('.category-item', { hasText: catName })
      .getByRole('button', { name: '确认删除', exact: true })
      .click();
    await expect(page.getByRole('button', { name: catName, exact: true })).toHaveCount(0, { timeout: 15_000 });
    await page.click('.category-manager-close');

    await expect(itemA).toBeVisible({ timeout: 15_000 });
    await expect(itemB).toBeVisible();

    // 清理本用例创建的任务，避免共享 E2E 库累积脏数据
    await deleteTaskViaUI(page, titleA);
    await deleteTaskViaUI(page, titleB);
    await manualSync(page);
  });

  test('刷新页面后分类保持', async ({ page }) => {
    await login(page);

    const catName = `P-${Date.now()}`;
    await page.click('.category-manage-btn');
    await addCategory(page, catName);
    await page.click('.category-manager-close');

    // 刷新：内存令牌清空，经 HttpOnly refresh cookie 恢复会话；分类来自本地缓存/服务端
    await page.reload();
    const taskInput = page.locator('input[placeholder="输入新任务..."]');
    const emailInput = page.locator('input[name="email"]');
    await Promise.race([
      taskInput.waitFor({ state: 'visible', timeout: 15_000 }),
      emailInput.waitFor({ state: 'visible', timeout: 15_000 }),
    ]).catch(() => {});
    if (await emailInput.isVisible().catch(() => false)) {
      // 刷新未自动恢复会话时手动登录（分类仍应保持）
      await page.fill('input[name="email"]', ADMIN_EMAIL);
      await page.fill('input[name="password"]', ADMIN_PASSWORD);
      await page.click('button:has-text("Login")');
    }
    await expect(taskInput).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole('button', { name: catName, exact: true })).toBeVisible({ timeout: 15_000 });

    // 清理：删除本用例创建的分类
    await page.click('.category-manage-btn');
    await page
      .locator('.category-item', { hasText: catName })
      .getByRole('button', { name: '删除', exact: true })
      .click();
    await page
      .locator('.category-item', { hasText: catName })
      .getByRole('button', { name: '确认删除', exact: true })
      .click();
    await expect(page.getByRole('button', { name: catName, exact: true })).toHaveCount(0, { timeout: 15_000 });
  });
});
