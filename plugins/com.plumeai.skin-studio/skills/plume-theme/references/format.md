# 布景文件格式

```json
{
  "name": "秋日",
  "backdrop": {
    "inks": [{ "key": "o", "light": "#F28C38", "dark": "#EE8B3C", "twinkle": false }],
    "sprites": [{ "id": "leaf", "rows": [".o.", "ooo", ".o."], "glow": "o" }],
    "layers": [{ "motion": "fall", "sprites": ["leaf"], "count": 20, "minSpeed": 10, "maxSpeed": 18, "sway": 12 }],
    "mascotHat": "hat"
  }
}
```

一格约等于屏幕上 1.5 个点。普通大小的窗口里，首页宽约 660 格，输入框宽约 460 格，从顶边到输入框约 235 格。

## inks：颜色，1 到 32 种

- `key`：一个字母或数字，在 `rows` 里代表这种颜色。
- `light`、`dark`：浅色和深色下的颜色，`#RRGGBB` 或带透明度的 `#RRGGBBAA`。
- `twinkle`：写 `true` 就像灯一样一明一暗。

## sprites：小图，1 到 32 张，边长不超过 96 格

- `rows`：每行一个字符串，长度要相同，`.` 是透明。
- `glow`：写一种颜色的 `key`，身后衬一圈这个颜色的柔光。

## layers：图层，1 到 8 层，同屏的小图合计不超过 120 个

| `motion` | 是什么 | 要写的字段 |
| :-- | :-- | :-- |
| `fall` | 往下飘 | `count`、`minSpeed`、`maxSpeed`（格/秒，不超过 120），可加 `sway`、`settleInk`（落到输入框上沿积一层） |
| `rise` | 往上飘 | `count`、`minSpeed`、`maxSpeed`，可加 `sway` |
| `burst` | 像烟花一样绽放 | `count`（同时最多几朵，每朵算 30 个小图）、`minGapMs`、`maxGapMs`（1000 到 600000） |
| `still` | 不动 | `place` 和 `anchors`，可加 `sway` 让它轻轻晃 |

`still` 的 `place` 有两种：

- `ledge`：站在输入框上沿。`anchors` 的 `y` 是离台面多高，写大一点就浮在空中。
- `top`：从顶边挂下来，会自动画一根挂绳。`y` 是绳子的长度。

`anchors` 每项是 `{ "from": "left" | "center" | "right", "x": 30, "y": 0 }`，`x` 是小图中线离那一边几格。小图按 `sprites` 的顺序取，放不下、压到标题或互相重叠的会被略去，写在前面的优先。

想让花环铺满顶边，写 `"place": "top", "repeat": true`，只放一张小图，不写 `anchors`。小图的左右两边要能接上。

## mascotHat：小狐狸的帽子

写一张小图的 `id`，不超过 32×16 格。底边正中贴着头顶，狐狸的头宽 26 格，帽子画 25 到 31 格宽正好。
