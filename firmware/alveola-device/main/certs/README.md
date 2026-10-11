# main/certs

`server-root.crt` — корень серверов (якорь доверия прошивки к точке входа
устройств и брокеру, R1.1.1). Файл встраивается в образ
(`EMBED_TXTFILES` в `main/CMakeLists.txt`) и в репозиторий не входит:
у каждой среды свой корень. Перед сборкой его кладёт `make firmware-build`
(`SERVER_ROOT=<путь>`, по умолчанию корень dev `deploy/compose/pki/server-root.crt`);
для партии пилота — `server-root.crt` из каталога процедуры PKI
(`deploy/pki/pki.sh`, 13-runbook.md, плейбук 4.43).
