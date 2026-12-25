.code16
.text
.globl _start
_start:
    cli
    xor %ax, %ax
    mov %ax, %ds
    mov %ax, %ss
    mov $0x7C00, %sp
    mov $0x03, %ax
    int $0x10
    mov $0xB800, %ax
    mov %ax, %es
    xor %di, %di
    mov $2000, %cx
    mov $0x0720, %ax
    rep stosw
    mov $msg, %si
    xor %di, %di
    call puts
    mov $3, %bp
    sti
main:
    hlt
    movb mode, %al
    cmp $1, %al
    jb keychk
    incw tickv
    mov tickv, %bx
    mov $3840, %di
    call putnum
keychk:
    movb mode, %al
    cmp $2, %al
    jb main
    mov $1, %ah
    int $0x16
    jz main
    xor %ah, %ah
    int $0x16
    mov %bp, %ax
    mov $160, %cx
    mul %cx
    mov %ax, %di
    mov $sout, %si
    call puts
    mov %bp, %bx
    add $24, %di
    call putnum
    inc %bp
    cmp $22, %bp
    jle main
    mov $3, %bp
    jmp main
puts:
    lodsb
    or %al, %al
    jz 1f
    mov %al, %es:(%di)
    inc %di
    movb $0x07, %es:(%di)
    inc %di
    jmp puts
1:  ret
putnum:
    mov $4, %cx
    mov %bx, %ax
2:  rol $4, %ax
    mov %al, %dl
    and $0x0F, %dl
    add $'0, %dl
    cmp $'9, %dl
    jle 3f
    add $7, %dl
3:  mov %dl, %es:(%di)
    inc %di
    movb $0x0E, %es:(%di)
    inc %di
    loop 2b
    ret
.org 378
tickv: .word 0
.org 380
mode:  .byte 1
.org 384
sout:  .asciz "QE-OUT line"
.org 448
msg:   .asciz "QE-GUEST-SCREEN"
.org 510
.word 0xAA55
