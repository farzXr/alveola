# Бакеты стека наблюдаемости (R2.6.1; 12-deployment-plan.md, разделы 1.1
# и 4; 13a-technology-stack.md, раздел 7): фрагменты и индекс журналов
# Loki, блоки трасс Tempo — в рабочем пуле кластера (aws.objects), рядом с
# пространством имён observability (deploy/observability). Ключ доступа
# сервисного пользователя с доступом к обоим бакетам администратор
# создаёт в панели и передаёт deploy/observability/install.sh.
#
# Срок хранения задают сами хранилища: compactor Loki — 90 суток
# (deploy/monitoring/loki/retention.yaml), compactor Tempo — 14 суток
# (deploy/observability/values/tempo.yaml). Правило жизненного цикла бакета
# не ставится: оно удаляло бы по дате и служебные объекты, которые Loki и
# Tempo записывают однажды (cluster_seed.json) или редко (запросы на
# удаление). Версионирования нет: перезапись блока при уплотнении —
# штатная работа хранилища, а не потеря данных. При отказе региона журналы
# и трассы не восстанавливаются — это диагностические данные, а не
# данные клиентов; в регион восстановления они не копируются.

resource "aws_s3_bucket" "logs" {
  count    = var.observability_buckets == null ? 0 : 1
  provider = aws.objects

  bucket = var.observability_buckets.logs
}

resource "aws_s3_bucket" "traces" {
  count    = var.observability_buckets == null ? 0 : 1
  provider = aws.objects

  bucket = var.observability_buckets.traces
}
