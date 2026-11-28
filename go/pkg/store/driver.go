package store

// 本文件负责注册 database/sql 驱动。
//
// 为什么单独一个文件：驱动注册是**进程级副作用**（sql.Register），
// 必须被显式引入且只发生一次。放在 store.go 里会让「只想用方言定义」
// 的调用方也被迫链接驱动；放在这里则由本包的 Open 隐式保证。

import (
	// SQLite：纯 Go 实现（modernc.org/sqlite），无 cgo。
	// 注册的驱动名是 "sqlite"。
	_ "modernc.org/sqlite"
	// PostgreSQL：pgx 的 database/sql 适配层，注册驱动名 "pgx"。
	_ "github.com/jackc/pgx/v5/stdlib"
)
