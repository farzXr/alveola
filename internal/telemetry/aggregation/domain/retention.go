package domain

import "math"

// MaxRetentionDays — наибольший срок хранения, который вмещает колонка
// retention_days (UInt16, 06-data-contracts.md, раздел 4.4): около 179
// лет при наибольшем тарифном сроке 1825 суток (14-pricing-model.md).
const MaxRetentionDays = math.MaxUint16

// ValidRetention сообщает, допустим ли срок хранения: от суток до
// MaxRetentionDays. Ноль недопустим особо: TTL по такой строке удалил бы
// её при первом слиянии частей (06, раздел 3.2, retention_days).
func ValidRetention(days int32) bool { return days >= 1 && days <= MaxRetentionDays }
