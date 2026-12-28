"""太空：火箭、行星、小飞碟，星星一闪一闪。用法：python3 space.py 输出.json"""
import math
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "scripts"))
from art import Art, at, ink, save, sprite

# 带环的行星：先画后半圈环，再画星球，最后画前半圈环
planet = Art(51, 33)
def ring(front):
    for t in range(0, 720):
        a = t * math.pi / 360
        if (math.sin(a) > 0) == front:
            for k, rx, ry in (("t", 24.5, 6.6), ("n", 22.8, 5.7), ("t", 21, 4.9)):
                x, y = rx * math.cos(a), ry * math.sin(a)
                planet.dot(k, (25 + x * .94 + y * .34, 16 - x * .34 + y * .94))
ring(False)
planet.oval("p", 11, 2, 39, 30).tint("P", lambda x, y: (x - 21) ** 2 + (y - 12) ** 2 > 210, "p").tint("q", lambda x, y: (x - 20) ** 2 + (y - 10) ** 2 < 34, "p")
planet.tint("P", lambda x, y: 11 <= y - x * .12 + 2 * math.sin(x / 5) < 13, "p").tint("q", lambda x, y: 20 <= y - x * .1 + 1.5 * math.sin(x / 4) < 21.5, "p")
ring(True)

# 月面：一溜坑坑洼洼的灰土，火箭和天线站在上面
def ground(w, h, craters):
    g = Art(w, h)
    for x in range(w):
        lift = math.sin(math.pi * (x + .5) / w) ** .45 * (h - 2) + .8 * math.sin(x / 4)
        g.box("g", x, h - 1 - lift, x, h - 1)
    g.tint("G", lambda x, y: y > h - 3, "g")
    for x, y, r in craters:
        g.oval("G", x - r, y - r * .5, x + r, y + r * .5).oval("m", x - r + 1, y - r * .5 + 1, x + r, y + r * .5)
    return g.edge("m", "g").tint("G", lambda x, y: y == h - 1)

rocket = Art(37, 62)
rocket.paste(ground(37, 9, ()), 0, 53)
rocket.poly("r", (8, 34), (3, 50), (12, 46)).poly("R", (28, 34), (33, 50), (24, 46))                         # 两侧尾翼
rocket.poly("w", (18, 0), (11, 13), (9, 28), (11, 46), (25, 46), (27, 28), (25, 13))                        # 箭身
rocket.tint("s", lambda x, y: x > 21 - (y < 12), "w").tint("r", lambda x, y: y < 12, "w").tint("R", lambda x, y: y < 12, "s")
rocket.box("R", 11, 42, 25, 43).box("t", 13, 47, 23, 49).box("G", 14, 49, 22, 49)
rocket.edge("m", "ws")                                                                                       # 白色的东西描一圈边，浅色下才看得清
rocket.oval("t", 12, 17, 24, 29).oval("b", 14, 19, 22, 27).tint("B", lambda x, y: x + y > 42, "b").dot("w", (16, 21), (17, 21), (16, 22))
rocket.poly("r", (18, 33), (16, 48), (20, 48)).line("m", (12, 32), (12, 40))
rocket.line("G", (12, 49), (9, 56), w=2).line("G", (24, 49), (27, 56), w=2)

rover = Art(39, 27)                                                                                          # 月球车
rover.box("w", 7, 11, 29, 17).tint("s", lambda x, y: y > 15, "w").box("t", 5, 17, 32, 18).poly("b", (9, 11), (12, 5), (20, 5), (20, 11)).tint("B", lambda x, y: x > 16, "b").dot("w", (12, 7), (11, 8))
rover.line("G", (27, 11), (27, 4)).oval("s", 23, 0, 34, 6).tint("w", lambda x, y: x + y * 1.4 < 33, "s").dot("y", (35, 2), (34, 2))
for x in (6, 16, 27):
    rover.oval("D", x - 1, 17, x + 8, 26).oval("s", x + 1, 19, x + 6, 24).oval("D", x + 3, 21, x + 4, 22)
rover.box("r", 22, 13, 26, 14).edge("m", "w")

flag = Art(19, 29)
flag.box("s", 2, 0, 3, 28).dot("y", (2, 0), (3, 0)).poly("r", (4, 2), (18, 3), (16, 7), (18, 12), (4, 11)).tint("R", lambda x, y: (x + y // 2) % 7 == 0 or y > 10, "r").oval("w", 7, 4, 11, 8)

rock = Art(23, 11).paste(ground(23, 11, ((8, 6, 3), (16, 8, 2))), 0, 0)

ufo = Art(33, 21)
ufo.oval("b", 9, 0, 23, 15).tint("B", lambda x, y: x > 18, "b").dot("w", (12, 3), (13, 2), (12, 4)).oval("s", 0, 8, 32, 17).tint("w", lambda x, y: y < 11, "s").tint("m", lambda x, y: y > 14, "s")
for i, x in enumerate((4, 10, 16, 22, 28)):
    ufo.box("1" if i % 2 else "2", x - 1, 12, x, 13)
ufo.edge("m", "ws").box("m", 12, 17, 20, 18).box("y", 14, 19, 18, 19)

moon = Art(25, 25)
moon.oval("c", 0, 0, 24, 24).tint("d", lambda x, y: (x - 9) ** 2 + (y - 9) ** 2 > 150, "c")
for x, y, r in ((8, 7, 3), (16, 12, 4), (7, 16, 2), (14, 20, 2), (17, 4, 1)):
    moon.oval("d", x - r, y - r, x + r, y + r).oval("e", x - r + 1, y - r + 1, x + r, y + r)

hat = Art(27, 14)                                                                                            # 外星人天线
hat.box("s", 1, 11, 25, 13).tint("m", lambda x, y: y == 13, "s")
for x0, x1, k in ((8, 4, "1"), (18, 22, "2")):
    hat.line("m", (x0, 11), ((x0 + x1) / 2 + (1 if x0 < 13 else -1), 7), (x1, 4)).oval(k, x1 - 2, 0, x1 + 2, 4).dot("w", (x1 - 1, 1))

star = Art(7, 7).line("y", (3, 0), (3, 6)).line("y", (0, 3), (6, 3)).box("y", 2, 2, 4, 4).dot("w", (3, 3))
spark = Art(3, 3).line("y", (1, 0), (1, 2)).line("y", (0, 1), (2, 1))

save(sys.argv[1], "太空", [
    ink("w", "#FFFFFF", "#F4F6FA"), ink("s", "#D5DBE6", "#BCC4D2"), ink("m", "#A9B2C3", "#8E98AB"), ink("g", "#C9CEDA", "#6F7688"), ink("G", "#8D95A8", "#535A6B"), ink("t", "#F0B65A", "#EDB55C"), ink("n", "#FFD892", "#FFDB9A"),
    ink("p", "#8E7BEA", "#8F7DEB"), ink("P", "#6B57CC", "#5F4DBB"), ink("q", "#B7A8FA", "#B6A7F8"), ink("r", "#EE5F5B", "#F0685F"), ink("R", "#C23F48", "#BC434A"), ink("b", "#79C3F2", "#74C0F0"), ink("B", "#4797D8", "#418FCF"),
    ink("D", "#4B5263", "#3E4454"), ink("c", "#FFE3A3", "#FFE7B0"), ink("d", "#F2C877", "#E8C27A"), ink("e", "#DDAC58", "#CFA25B"),
    ink("y", "#F7B733", "#FFE08A", True), ink("1", "#4FC98B", "#66E3A2", True), ink("2", "#F7A23B", "#FFB75A", True),
], [
    sprite("planet", planet), sprite("rocket", rocket), sprite("rover", rover), sprite("flag", flag), sprite("rock", rock), sprite("ufo", ufo, glow="1"), sprite("moon", moon, glow="c"),
    sprite("hat", hat), sprite("star", star), sprite("spark", spark), sprite("mote", ["y"]), sprite("rock2", ground(15, 7, ((7, 4, 2),))),
], [
    {"motion": "still", "place": "ledge", "sprites": ["rocket", "flag", "rock", "rover", "rock2"], "anchors": [at("left", 24), at("left", 54), at("left", 76), at("right", 84), at("right", 10)]},
    {"motion": "still", "place": "ledge", "sprites": ["planet", "moon"], "anchors": [at("left", 92, 118), at("right", 112, 142)]},
    {"motion": "still", "place": "ledge", "sprites": ["ufo"], "sway": 5, "anchors": [at("right", 34, 84)]},
    {"motion": "fall", "sprites": ["star", "spark"], "count": 16, "minSpeed": 2, "maxSpeed": 4, "sway": 2},
    {"motion": "rise", "sprites": ["mote", "spark"], "count": 40, "minSpeed": 1, "maxSpeed": 3, "sway": 2},
], hat="hat")
