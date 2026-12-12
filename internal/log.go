package menshen

import "log"

func logDebug(format string, v ...any) {
	log.Printf("[DEBUG] "+format, v...)
}

func logInfo(format string, v ...any) {
	log.Printf("[INFO] "+format, v...)
}

func logError(format string, v ...any) {
	log.Printf("[ERROR] "+format, v...)
}
