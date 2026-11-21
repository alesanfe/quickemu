module github.com/alesanfe/quickemu/tools/quickgetc

go 1.25.0

require (
	github.com/klauspost/compress v1.20.2
	github.com/ulikunitz/xz v0.5.15
)

require github.com/alesanfe/quickemu/tools/qelib v0.0.0

require (
	github.com/ebitengine/purego v0.8.0 // indirect
	github.com/go-ole/go-ole v1.2.6 // indirect
	github.com/google/renameio/v2 v2.0.0 // indirect
	github.com/lufia/plan9stats v0.0.0-20211012122336-39d0f177ccd0 // indirect
	github.com/power-devops/perfstat v0.0.0-20210106213030-5aafc221ea8c // indirect
	github.com/shirou/gopsutil/v4 v4.24.9 // indirect
	github.com/tklauser/go-sysconf v0.3.12 // indirect
	github.com/tklauser/numcpus v0.6.1 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	golang.org/x/sys v0.43.0 // indirect
)

replace github.com/alesanfe/quickemu/tools/qelib => ../qelib
