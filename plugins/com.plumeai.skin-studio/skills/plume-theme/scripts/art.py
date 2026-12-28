"""画首页布景用的小工具，只用 Python 标准库。用法见 ../examples。"""
import json
import math


class Art:
    """一张像素小图。在格子上直接画形状，颜色就是一个字符；坐标从左上角的 (0, 0) 起，两端都算在内。"""

    def __init__(self, w, h):
        self.w, self.h = w, h
        self.px = [["."] * w for _ in range(h)]

    def _set(self, k, x, y):
        x, y = round(x), round(y)
        if 0 <= x < self.w and 0 <= y < self.h:
            self.px[y][x] = k

    def dot(self, k, *points):
        for x, y in points:
            self._set(k, x, y)
        return self

    def box(self, k, x0, y0, x1, y1):
        for y in range(round(y0), round(y1) + 1):
            for x in range(round(x0), round(x1) + 1):
                self._set(k, x, y)
        return self

    def oval(self, k, x0, y0, x1, y1):
        cx, cy, rx, ry = (x0 + x1) / 2, (y0 + y1) / 2, (x1 - x0 + 1) / 2, (y1 - y0 + 1) / 2
        for y in range(math.floor(y0), math.ceil(y1) + 1):
            for x in range(math.floor(x0), math.ceil(x1) + 1):
                if ((x - cx) / rx) ** 2 + ((y - cy) / ry) ** 2 <= 1:
                    self._set(k, x, y)
        return self

    def line(self, k, *points, w=1):
        """依次连起各点；w 是笔画粗细。"""
        for (x0, y0), (x1, y1) in zip(points, points[1:]):
            n = max(1, math.ceil(max(abs(x1 - x0), abs(y1 - y0)) * 2))
            for i in range(n + 1):
                x, y = x0 + (x1 - x0) * i / n, y0 + (y1 - y0) * i / n
                if w <= 1:
                    self._set(k, x, y)
                else:
                    self.oval(k, x - (w - 1) / 2, y - (w - 1) / 2, x + (w - 1) / 2, y + (w - 1) / 2)
        return self

    def poly(self, k, *points):
        for y in range(self.h):
            for x in range(self.w):
                inside = False
                for (x0, y0), (x1, y1) in zip(points, points[1:] + points[:1]):
                    if (y0 > y) != (y1 > y) and x < (x1 - x0) * (y - y0) / (y1 - y0) + x0:
                        inside = not inside
                if inside:
                    self._set(k, x, y)
        return self.line(k, *points, points[0])

    def tint(self, k, where, only=None):
        """给已经画上的格子换色，用来打明暗：where(x, y) 为真的格子换成 k；only 限定只换哪几种颜色。"""
        for y in range(self.h):
            for x in range(self.w):
                c = self.px[y][x]
                if c != "." and (only is None or c in only) and where(x, y):
                    self.px[y][x] = k
        return self

    def edge(self, k, only=None):
        """描边：挨着透明格的格子换成 k。"""
        def empty(x, y):
            return not (0 <= x < self.w and 0 <= y < self.h) or self.px[y][x] == "."
        rim = [(x, y) for y in range(self.h) for x in range(self.w) if self.px[y][x] != "." and (only is None or self.px[y][x] in only)
               and (empty(x - 1, y) or empty(x + 1, y) or empty(x, y - 1) or empty(x, y + 1))]
        return self.dot(k, *rim)

    def erase(self, where):
        for y in range(self.h):
            for x in range(self.w):
                if where(x, y):
                    self.px[y][x] = "."
        return self

    def paste(self, other, x, y):
        for dy, row in enumerate(other.px):
            for dx, c in enumerate(row):
                if c != ".":
                    self._set(c, x + dx, y + dy)
        return self

    def rows(self, flip=False):
        return ["".join(reversed(r) if flip else r) for r in self.px]


def ink(key, light, dark=None, twinkle=False):
    """一种颜色。dark 不写就和 light 一样；twinkle 让这种颜色像灯一样一明一暗。"""
    out = {"key": key, "light": light, "dark": dark or light}
    return dict(out, twinkle=True) if twinkle else out


def sprite(name, art, glow=None, flip=False):
    """一张小图。glow 是一种颜色的字符，写了就在身后衬一圈柔光。"""
    out = {"id": name, "rows": art.rows(flip) if isinstance(art, Art) else list(art)}
    return dict(out, glow=glow) if glow else out


def at(side, x, y=0):
    """位置：side 是 left、center 或 right，x 是小图中线离那一边几格，y 是离台面多高（挂在顶上时是垂下多长）。"""
    return {"from": side, "x": x, "y": y} if y else {"from": side, "x": x}


def save(path, name, inks, sprites, layers, hat=None):
    """写出布景文件，没用到的颜色自动去掉。"""
    used = {c for s in sprites for r in s["rows"] for c in r} | {l["settleInk"] for l in layers if "settleInk" in l}
    missing = used - {"."} - {i["key"] for i in inks}
    if missing:
        raise SystemExit(f"这些颜色没有声明：{sorted(missing)}")
    backdrop = {"inks": [i for i in inks if i["key"] in used], "sprites": sprites, "layers": layers}
    if hat:
        backdrop["mascotHat"] = hat
    with open(path, "w", encoding="utf-8") as f:
        json.dump({"name": name, "backdrop": backdrop}, f, ensure_ascii=False)
    print(f"{path}：{len(backdrop['inks'])} 种颜色，{len(sprites)} 张小图，{len(layers)} 层")
