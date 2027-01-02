"""秋日：枫树、南瓜、蘑菇，枫叶慢慢往下飘。用法：python3 autumn.py 输出.json"""
import math
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "scripts"))
from art import Art, at, ink, save, sprite

LEAF = ["....k....", "..k.k.k..", "..kkkkk..", "kkkkkkkkk", ".kkkkkkk.", "..kkkkk..", ".kk.k.kk.", "....s....", "....s...."]


def leaf(k, dark, small=False):
    a = Art(9, 9)
    for y, row in enumerate(LEAF):
        for x, c in enumerate(row):
            if c != ".":
                a.dot(dark if c == "s" or (x == 4 and y > 1) else k, (x, y))
    if not small:
        return a
    b = Art(5, 5)
    return b.dot(k, (2, 0), (0, 1), (2, 1), (4, 1), (1, 2), (3, 2), (1, 3), (3, 3)).dot(dark, (2, 2), (2, 3), (2, 4))


# 顶边：一根细枝，挂着深浅不一的叶子，左右能接上
W = 96
branch = Art(W, 19)
sag = lambda x: 4 + 2.4 * math.sin(2 * math.pi * x / W) + 1.2 * math.sin(4 * math.pi * x / W + 1)
for x in range(W):
    branch.box("b", x, sag(x), x, sag(x) + (1 if x % 7 else 2))
    if x % 5 == 0:
        branch.dot("B", (x, sag(x)))
for i, (x, dy) in enumerate(((2, 2), (12, -3), (20, 3), (31, 1), (41, -3), (49, 4), (59, 1), (68, -3), (76, 3), (86, 0))):
    y = max(0, round(sag(x + 4)) + dy)
    branch.paste(leaf(*(("r", "R"), ("o", "O"), ("y", "Y"), ("o", "O"), ("r", "R"))[i % 5]), x, y)

# 枫树：一簇簇叶子从里到外叠起来，每簇左上受光、右下背光，看着才蓬松
tree = Art(55, 58)
tree.poly("b", (24, 57), (25, 34), (30, 34), (32, 57)).line("b", (27, 40), (17, 28), w=2).line("b", (29, 38), (39, 27), w=2).tint("B", lambda x, y: x < 27, "b")
tree.box("b", 22, 56, 34, 57)
clumps = [(10, 27, 8), (45, 26, 8), (17, 33, 7), (38, 33, 7), (27, 34, 8), (6, 21, 5), (49, 19, 5), (13, 18, 8), (42, 16, 8), (21, 9, 8), (34, 8, 8), (28, 5, 5), (22, 24, 9), (34, 23, 9), (28, 15, 9)]
for cx, cy, r in clumps:
    tree.oval("O", cx - r, cy - r * .8, cx + r, cy + r * .8)
    tree.oval("o", cx - r, cy - r * .8, cx + r - 3, cy + r * .8 - 3)
    for i in range(5):
        t = 3.5 + i * .42
        tree.oval("y" if i % 2 else "l", cx - 1 + (r - 3) * math.cos(t) * .9 - 1, cy - 1 + (r - 3) * math.sin(t) * .7 - 1, cx + (r - 3) * math.cos(t) * .9, cy + (r - 3) * math.sin(t) * .7)
tree.tint("r", lambda x, y: (x * 7 + y * 13) % 31 < 2, "oO").tint("R", lambda x, y: (x * 5 + y * 17) % 37 < 2 and x > 27, "O")

# 南瓜：五瓣，中间最亮
def pumpkin(w, h):
    p, m = Art(w, h), (w - 1) / 2
    for i, k in ((-2, "O"), (2, "O"), (-1, "o"), (1, "o"), (0, "l")):
        c, half = m + i * w * .17, w * (.16 if i else .15)
        p.oval(k, c - half, 4 + abs(i) * .6, c + half, h - 1 - (abs(i) == 2))
    p.tint("O", lambda x, y: y > h - 3, "ol").box("g", m - 1, 1, m + 1, 4).dot("g", (m + 2, 0), (m + 2, 1)).dot("G", (m - 1, 4), (m - 1, 3))
    return p.line("G", (m + 2, 4), (m + 5, 3), (m + 7, 5)) if w > 20 else p

shroom = Art(23, 23)
shroom.poly("c", (8, 11), (7, 22), (15, 22), (14, 11)).tint("d", lambda x, y: x > 12, "c").oval("r", 0, 0, 22, 20).erase(lambda x, y: y > 11 and not (8 <= x <= 14))
shroom.box("c", 8, 12, 14, 22).tint("d", lambda x, y: x > 12 or y == 12, "c").box("R", 1, 11, 21, 11)
shroom.oval("w", 4, 4, 8, 8).oval("w", 12, 2, 15, 5).oval("w", 15, 7, 18, 9).dot("w", (2, 9), (10, 9)).tint("R", lambda x, y: x > 17 and y > 4, "r")

acorn = Art(9, 11)
acorn.oval("a", 1, 3, 7, 10).dot("a", (4, 10)).box("b", 0, 3, 8, 4).box("b", 1, 2, 7, 2).box("B", 1, 3, 4, 3).box("b", 4, 0, 4, 1).dot("l", (2, 6), (2, 7))

basket = Art(31, 25)
basket.oval("b", 4, 0, 26, 24).erase(lambda x, y: (x - 15) ** 2 / 81 + (y - 12) ** 2 / 100 < 1 or y > 12)
for x, y, k in ((4, 7, "r"), (12, 6, "y"), (19, 7, "r"), (9, 9, "r"), (16, 9, "o")):
    basket.oval(k, x, y, x + 7, y + 7).dot("w", (x + 2, y + 2)).dot("g", (x + 4, y - 1))
basket.poly("B", (1, 13), (29, 13), (26, 24), (4, 24)).tint("b", lambda x, y: (x // 3 + y // 2) % 2 == 0 and y > 14, "B").box("a", 0, 12, 30, 14)

hat = Art(29, 14)  # 橡果帽
hat.oval("b", 0, 3, 28, 22).erase(lambda x, y: y > 13 or y < 2).tint("B", lambda x, y: (x + y) % 5 == 0 or (x - y) % 5 == 0, "b").box("a", 1, 12, 27, 13)
hat.box("b", 13, 0, 15, 3).dot("B", (13, 0), (13, 1), (13, 2)).tint("a", lambda x, y: x < 8 and (x + y) % 5 == 0, "B")

save(sys.argv[1], "秋日", [
    ink("r", "#E2553D", "#E8634A"), ink("R", "#B93A2B", "#B8402F"), ink("o", "#F28C38", "#EE8B3C"), ink("O", "#D66C22", "#C9662A"), ink("y", "#FFC24A", "#F7BC4C"), ink("Y", "#E59F27", "#D9982F"),
    ink("l", "#FFA95C", "#FFAA60"), ink("b", "#7A4E33", "#8A5B3D"), ink("B", "#9C6A45", "#A97750"), ink("a", "#C98B4E", "#C78C52"), ink("g", "#6E9A4E", "#6B964F"), ink("G", "#4F7A3C", "#4E7540"),
    ink("c", "#FFF1DC", "#F4E3CB"), ink("d", "#E8D0B0", "#CDB596"), ink("w", "#FFFFFF", "#FFF7EC"),
], [
    sprite("branch", branch), sprite("tree", tree), sprite("big", pumpkin(29, 23)), sprite("small", pumpkin(19, 16)), sprite("shroom", shroom), sprite("acorn", acorn), sprite("basket", basket),
    sprite("hat", hat), sprite("leaf1", leaf("r", "R")), sprite("leaf2", leaf("o", "O")), sprite("leaf3", leaf("y", "Y")), sprite("bit1", leaf("o", "O", True)), sprite("bit2", leaf("y", "Y", True)),
], [
    {"motion": "still", "place": "top", "sprites": ["branch"], "repeat": True},
    {"motion": "still", "place": "ledge", "sprites": ["tree", "big", "small", "shroom", "basket", "acorn"], "anchors": [at("left", 30), at("left", 71), at("left", 97), at("right", 104), at("right", 80), at("right", 10)]},
    {"motion": "fall", "sprites": ["leaf1", "leaf2", "leaf3"], "count": 13, "minSpeed": 12, "maxSpeed": 19, "sway": 16},
    {"motion": "fall", "sprites": ["bit1", "bit2"], "count": 16, "minSpeed": 9, "maxSpeed": 14, "sway": 11},
], hat="hat")
