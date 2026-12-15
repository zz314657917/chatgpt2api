# Task 039 · 编辑器与项目导航

## 交付

- `web/src/app/game-promo/promo-editor.tsx`：共享游戏资料、参考图、模型设置以及推广文案由 `PromoEditor` 渲染，主页面按 `scope:project.id` 设置 `key`。项目名称和游戏名称分开编辑。空间充足时资料并列；窄容器按单列展示，轮播主题与文案保持成对。
- 参考图保留多图上传、原图导入、素材库分页、点击放大、移除和用途自定义。新增图片默认用途为“风格”，参考图限额仍为模型上限减去一张主图。缩略图横排并限制列表高度。
- 模型使用主页面提供的 `promoModels` 规则。已就绪时模型设置默认折叠，有目录、当前选项或批次模型异常时默认展开。
- 推广文案支持 AI（通过 `onDraft`）、取消进行中的文案任务、手填标题/卖点/五组轮播、查看原始返回和恢复历史文案。主控通过 `#promo-copy` 定位。共享资料、标题、卖点和历史恢复会重置确认，轮播单独修改不传重置标志；确认入口留在主控底栏。`application` 模式仅显示共享资料、参考图和模型设置。
- `web/src/app/game-promo/project-sidebar.tsx`：项目管理名独立显示，进度用 `isDesignCurrent` 计算，新增 `onCampaign(project)`。桌面栏从 1240px 起显示：收起 48px、固定展开 210px，悬浮时覆盖工作区，避免触发重新排版。低于 1240px 显示 `MobileProjectDrawer`。

## 验证

- 在 `web` 执行 `npm.cmd run lint`，通过；仅有 `src/app/beads/upstream/workspace-canvas.tsx` 两条既有 Hook 警告。
- 执行 `npm.cmd exec -- tsc -b`，首次检查只发现并行集成中的 `page.tsx` 两处缺少 `onCampaign`，两份交付源码无类型错误。整页构建和浏览器交互需在主页面集成后统一确认。
- 未发起真实生成、素材请求或写入真实用户项目。
