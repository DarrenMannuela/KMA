package handler

import (
	"log"
	"sync"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var (
	dbInstance *gorm.DB
	dbOnce     sync.Once
)

// dbDSN opens the database so that several requests can use it at once
// without "database is locked" errors:
//   - _journal_mode=WAL: reads don't wait for a write, and a write doesn't
//     wait for reads.
//   - _txlock=immediate: a transaction takes the write lock when it begins.
//     One that started reading and then tried to write could otherwise fail
//     at once with SQLITE_BUSY (the busy timeout doesn't cover that upgrade);
//     this way it waits its turn like any other write.
//   - _busy_timeout=5000: a write waits up to 5s for the lock.
//   - _synchronous=NORMAL: with WAL this never corrupts the database; at worst
//     a power cut loses the last moment of writes, and a commit no longer
//     waits for the disk twice.
//   - _foreign_keys=on: every connection in the pool enforces the cascades.
const dbDSN = "./db_data/kma.sqlite?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate&_synchronous=NORMAL"

// Connect returns the shared connection pool. A small pool, not a single
// connection: with one, a page's ten parallel reads ran one after another and
// a slow request held up everyone. SQLite still allows one writer at a time;
// the settings above make writers queue for it instead of failing.
func Connect() *gorm.DB {
	dbOnce.Do(func() {
		conn, err := gorm.Open(sqlite.Open(dbDSN), &gorm.Config{
			// Only slow queries and real errors reach the log, not every
			// "record not found" a lookup expects.
			Logger: logger.New(log.Default(), logger.Config{
				SlowThreshold:             500 * time.Millisecond,
				LogLevel:                  logger.Warn,
				IgnoreRecordNotFoundError: true,
			}),
		})
		if err != nil {
			log.Fatalf("Failed to open database: %v", err)
		}

		sqlDB, err := conn.DB()
		if err != nil {
			log.Fatalf("Failed to get underlying sql.DB: %v", err)
		}
		sqlDB.SetMaxOpenConns(4)
		sqlDB.SetMaxIdleConns(4)
		// A local file never needs its connections replaced; keeping them
		// keeps SQLite's page cache warm too.
		sqlDB.SetConnMaxLifetime(0)

		dbInstance = conn
	})
	return dbInstance
}
