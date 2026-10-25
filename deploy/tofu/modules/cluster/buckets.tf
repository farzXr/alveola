# Бакеты окружения (12-deployment-plan.md, раздел 4, строка «Объектное
# хранилище»). Ключи доступа сервисных пользователей создаёт администратор
# в панели и передаёт install.sh (секреты кластера): в состоянии OpenTofu
# секретов нет.

# Копии PostgreSQL и ClickHouse, архив журнала предзаписи — сразу в регион
# восстановления: встроенной межрегиональной репликации бакетов у Selectel
# нет. Блокировка объектов в режиме Compliance на срок хранения (M-72,
# M-73): удалить копию раньше срока не может никто, включая владельца
# ключа. Неактуальные версии старше срока убирает задание backup-prune.
resource "aws_s3_bucket" "backups" {
  provider = aws.backup

  bucket              = var.buckets.backups
  object_lock_enabled = true

  lifecycle {
    # Удаление бакета копий — только правкой модуля, не опечаткой в плане.
    prevent_destroy = true
  }
}

resource "aws_s3_bucket_versioning" "backups" {
  provider = aws.backup

  bucket = aws_s3_bucket.backups.id
  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_object_lock_configuration" "backups" {
  provider = aws.backup

  bucket = aws_s3_bucket.backups.id
  rule {
    default_retention {
      mode = "COMPLIANCE"
      days = var.buckets.retention
    }
  }

  depends_on = [aws_s3_bucket_versioning.backups]
}

# Образы прошивки (R1.2.1): с версионированием — опубликованный образ не
# теряется при перезаписи ключа. При отказе региона не восстанавливается:
# подписанные образы повторно загружает ответственный за выпуск (12,
# раздел 4).
resource "aws_s3_bucket" "firmware" {
  provider = aws.objects

  bucket = var.buckets.firmware
}

resource "aws_s3_bucket_versioning" "firmware" {
  provider = aws.objects

  bucket = aws_s3_bucket.firmware.id
  versioning_configuration {
    status = "Enabled"
  }
}

# Архивы выгрузки данных организации (R1.5.2): без версионирования и
# блокировки — архив удаляется по сроку и при удалении данных организации
# (FR-47), версия-копия нарушила бы удаление.
resource "aws_s3_bucket" "exports" {
  provider = aws.objects

  bucket = var.buckets.exports
}
