### DONE: task-039-promo-workspace

- `web/src/app/game-promo/design-gallery.tsx` 导出 `DesignGallery` 和 `SizeGallery`，由页面提供容器、标签与主操作。主视觉跨两列，其余八张使用两列缩略卡；无图只占一行状态区，卡片可以勾选，原图可用共用图片查看器放大。
- 每张设计使用触屏可操作的弹层管理修正、生成／重试、上传替换、取消任务和历史。过期图只在历史内可见，切换主视觉历史版本需重新确认；进行中的任务仍可取消，进行中的批次禁止替换或变更选中历史版本。
- 尺寸预览按「设计 ID + 目标宽高」合并，保留 16 个导出入口和各槽位裁剪写入。缺图或过期图不给出可用导出按钮。裁剪支持鼠标及触屏拖动、滑块缩放、像素显示、重置及放大实际画布裁剪结果。
- 检查：`node_modules\.bin\tsc.cmd --noEmit --incremental false` 退出 0；`npm.cmd run lint` 退出 0，报告 `beads/upstream/workspace-canvas.tsx` 既有的两条 Hook 依赖警告。
- 完整构建与本地 mock Playwright 验收由主控在整合后执行。本开发过程未发起实际生成、未提交 Git、未写入项目数据。
