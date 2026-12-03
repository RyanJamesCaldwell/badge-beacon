import time

from machine import Pin, PWM
from badgeware import PixelFont, brushes, display, screen, shapes

pins = (Pin.board.CL0, Pin.board.CL1, Pin.board.CL2, Pin.board.CL3)
lights = []
try:
    screen.font = PixelFont.load("/system/assets/fonts/absolute.ppf")
    for pin in pins:
        light = PWM(Pin(pin, Pin.OUT))
        light.freq(1000)
        light.duty_u16(0)
        lights.append(light)
    for index, light in enumerate(lights):
        screen.brush = brushes.color(5, 9, 20)
        screen.clear()
        screen.brush = brushes.color(211, 250, 55)
        screen.text("CASE LIGHT", 18, 30)
        screen.text("CL" + str(index), 56, 55)
        screen.brush = brushes.color(38, 231, 234)
        screen.draw(shapes.rectangle(20, 84, 120, 4))
        display.update()
        print("case light CL" + str(index))
        light.duty_u16(45000)
        time.sleep_ms(1000)
        light.duty_u16(0)
        time.sleep_ms(200)
finally:
    for light in lights:
        light.duty_u16(0)
        light.deinit()
    for pin in pins:
        Pin(pin, Pin.OUT, value=0)
    print("case lights off")
