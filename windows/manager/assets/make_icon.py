from PIL import Image, ImageDraw
S = 1024
img = Image.new("RGBA", (S, S), (0,0,0,0))
# gradient
grad = Image.new("RGBA", (S,S))
gd = ImageDraw.Draw(grad)
for y in range(S):
    for_x = y / (S-1)
    r = int(74 + (0-74)*for_x*0.85)
    g = int(168 + (98-168)*for_x*0.85)
    b = int(255 + (204-255)*for_x*0.85)
    gd.line([(0,y),(S,y)], fill=(r,g,b,255))
mask = Image.new("L", (S,S), 0)
md = ImageDraw.Draw(mask)
md.rounded_rectangle([40,40,S-40,S-40], radius=232, fill=255)
img.paste(grad, (0,0), mask)
d = ImageDraw.Draw(img)
# inner highlight
d.rounded_rectangle([40,40,S-40,S-40], radius=232, outline=(255,255,255,60), width=6)
# glyph
cx, cy = S/2, S/2
scale = S/1024.0
def P(x,y): return (cx + (x-512)*scale, cy + (y-512)*scale)
top = P(512, 300); left = P(330, 690); right = P(694, 690)
w = int(46*scale)
d.line([(top[0]-8*scale, top[1]+150*scale), (left[0]+40*scale, left[1]-10*scale)], fill=(255,255,255,235), width=w, joint="curve")
d.line([(top[0]+8*scale, top[1]+150*scale), (right[0]-40*scale, right[1]-10*scale)], fill=(255,255,255,235), width=w, joint="curve")
d.line([(left[0]+50*scale, left[1]+18*scale), (right[0]-50*scale, right[1]+18*scale)], fill=(255,255,255,235), width=w, joint="curve")
r = int(95*scale)
for p in (top, left, right):
    d.ellipse([p[0]-r,p[1]-r,p[0]+r,p[1]+r], fill=(255,255,255,255))
img.save("farm-1024.png")
img.save("farm.ico", sizes=[(16,16),(24,24),(32,32),(48,48),(64,64),(128,128),(256,256)])
print("ok")
