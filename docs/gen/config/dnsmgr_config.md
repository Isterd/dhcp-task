# Protocol Documentation
<a name="top"></a>

## Table of Contents

- [dnsmgr/config/v1/config.proto](#dnsmgr_config_v1_config-proto)
    - [Backup](#dnsmgr-config-v1-Backup)
    - [Cluster](#dnsmgr-config-v1-Cluster)
    - [Config](#dnsmgr-config-v1-Config)
    - [Listen](#dnsmgr-config-v1-Listen)
    - [Log](#dnsmgr-config-v1-Log)
    - [Peer](#dnsmgr-config-v1-Peer)
  
    - [ApplyMode](#dnsmgr-config-v1-ApplyMode)
    - [DriftPolicy](#dnsmgr-config-v1-DriftPolicy)
    - [LogFormat](#dnsmgr-config-v1-LogFormat)
    - [LogLevel](#dnsmgr-config-v1-LogLevel)
    - [Role](#dnsmgr-config-v1-Role)
  
- [Scalar Value Types](#scalar-value-types)



<a name="dnsmgr_config_v1_config-proto"></a>
<p align="right"><a href="#top">Top</a></p>

## dnsmgr/config/v1/config.proto



<a name="dnsmgr-config-v1-Backup"></a>

### Backup
Резервная копия состояния на отдельном диске.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| dir | [string](#string) |  | Каталог, куда смонтирован резервный диск. Обязателен, дефолта нет. Сам каталог сервис не создаёт; копия лежит в &lt;dir&gt;/dnsmgr/. |
| required | [bool](#bool) | optional | Отклонять запись, если резервная копия недоступна. По умолчанию true. |
| require_mountpoint | [bool](#bool) | optional | Считать резервную копию доступной, только если dir — точка монтирования (st_dev отличается от родителя). По умолчанию true. |






<a name="dnsmgr-config-v1-Cluster"></a>

### Cluster
Кластер: главный выполняет запись и рассылает состояние ведомым, ведомые
пересылают запись главному. Связи между полями (сколько пиров у какой
роли, обязательность listen) проверяет dnsmgrd после этих правил.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| role | [Role](#dnsmgr-config-v1-Role) |  | Роль узла. В YAML — короткое имя (standalone, primary, follower) или полное (ROLE_PRIMARY). По умолчанию standalone. |
| listen | [string](#string) |  | Адрес host:port межузлового TCP-слушателя. Обязателен для primary и follower, запрещён для standalone. TLS и аутентификации нет: адрес должен быть доступен только из сети кластера. |
| peers | [Peer](#dnsmgr-config-v1-Peer) | repeated | Другие узлы: у главного — все ведомые, у ведомого — ровно один главный. Для standalone — пусто. |
| sync_interval | [google.protobuf.Duration](#google-protobuf-Duration) |  | Как часто ведомый спрашивает состояние главного. По умолчанию 10s. |
| push_timeout | [google.protobuf.Duration](#google-protobuf-Duration) |  | Таймаут межузлового вызова: рассылка состояния и опрос узлов для ListServers. По умолчанию 2s. |
| startup_peer_timeout | [google.protobuf.Duration](#google-protobuf-Duration) |  | Сколько главный ждёт ответа всех ведомых после старта, прежде чем открыть запись. По умолчанию 30s. |






<a name="dnsmgr-config-v1-Config"></a>

### Config
Конфигурация dnsmgrd. Загружается из YAML (YAML → JSON → protojson),
незаданные поля заполняются дефолтами, затем конфиг проверяется
protovalidate. Правила ниже относятся к конфигу после применения дефолтов.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| node_id | [string](#string) |  | Идентификатор узла, записывается в состояние. По умолчанию — hostname (до 64 символов, HOST_NAME_MAX). |
| max_servers | [uint32](#uint32) | optional | Максимальное число DNS-серверов в desired. По умолчанию 3. Больше трёх не допускается: glibc использует только первые три (MAXNS). optional: явный 0 должен отклоняться, а не заменяться дефолтом. |
| resolv_conf_path | [string](#string) |  | Путь к управляемому resolv.conf. По умолчанию /etc/resolv.conf. |
| apply_mode | [ApplyMode](#dnsmgr-config-v1-ApplyMode) |  | Способ записи resolv.conf. В YAML — короткое имя значения (auto) или полное (APPLY_MODE_AUTO). По умолчанию auto. |
| bootstrap_from_resolv_conf | [bool](#bool) |  | Импортировать nameserver&#39;ы из resolv.conf при первом запуске (нет ни одной валидной копии состояния). По умолчанию false. |
| state_dir | [string](#string) |  | Каталог основной копии состояния (системный диск). По умолчанию /var/lib/dnsmgr. |
| backup | [Backup](#dnsmgr-config-v1-Backup) |  | Резервная копия состояния. |
| drift_policy | [DriftPolicy](#dnsmgr-config-v1-DriftPolicy) |  | Политика при расхождении resolv.conf с desired. В YAML — короткое имя значения (report) или полное. По умолчанию report. |
| debounce | [google.protobuf.Duration](#google-protobuf-Duration) |  | Пауза после последнего события файловой системы перед чтением resolv.conf. По умолчанию 0.2s. |
| rescan_interval | [google.protobuf.Duration](#google-protobuf-Duration) |  | Период полного перечитывания resolv.conf и проверки резервного диска. По умолчанию 30s. |
| listen | [Listen](#dnsmgr-config-v1-Listen) |  | Слушатели gRPC. |
| log | [Log](#dnsmgr-config-v1-Log) |  | Логирование. |
| cluster | [Cluster](#dnsmgr-config-v1-Cluster) |  | Кластер из нескольких узлов. По умолчанию role standalone: узел работает один, и остальные поля блока не задаются. |






<a name="dnsmgr-config-v1-Listen"></a>

### Listen
Слушатели gRPC.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| unix_socket | [string](#string) |  | Путь к unix socket. По умолчанию /run/dnsmgr/grpc.sock. |
| unix_socket_mode | [string](#string) |  | Права на unix socket, восьмеричная строка. По умолчанию &#34;0600&#34;. |
| tcp_address | [string](#string) |  | Адрес TCP-слушателя host:port; пусто — выключен. TLS не поддерживается. |
| reflection | [bool](#bool) |  | Включить gRPC reflection. По умолчанию false. |






<a name="dnsmgr-config-v1-Log"></a>

### Log
Логирование (log/slog).


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| level | [LogLevel](#dnsmgr-config-v1-LogLevel) |  | Уровень. По умолчанию info. |
| format | [LogFormat](#dnsmgr-config-v1-LogFormat) |  | Формат записей. По умолчанию text. |
| add_source | [bool](#bool) |  | Добавлять в записи файл и строку вызова. По умолчанию false. |






<a name="dnsmgr-config-v1-Peer"></a>

### Peer
Другой узел кластера.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| node_id | [string](#string) |  | node_id этого узла, как в его конфиге. |
| address | [string](#string) |  | Адрес host:port его межузлового слушателя (cluster.listen). |





 


<a name="dnsmgr-config-v1-ApplyMode"></a>

### ApplyMode
Способ записи resolv.conf.

| Name | Number | Description |
| ---- | ------ | ----------- |
| APPLY_MODE_UNSPECIFIED | 0 | Не задан; в конфиге не допускается. |
| APPLY_MODE_AUTO | 1 | rename, а при EBUSY/EXDEV/EROFS (bind mount) — запись на месте. |
| APPLY_MODE_RENAME | 2 | Только rename; при bind mount запись завершается ошибкой. |
| APPLY_MODE_INPLACE | 3 | Всегда запись на месте (truncate &#43; write). |



<a name="dnsmgr-config-v1-DriftPolicy"></a>

### DriftPolicy
Политика при расхождении resolv.conf с desired.

| Name | Number | Description |
| ---- | ------ | ----------- |
| DRIFT_POLICY_UNSPECIFIED | 0 | Не задана; в конфиге не допускается. |
| DRIFT_POLICY_REPORT | 1 | Только показывать расхождение в ListServers и логе. |
| DRIFT_POLICY_ENFORCE | 2 | Возвращать desired после debounce, с экспоненциальным backoff. |



<a name="dnsmgr-config-v1-LogFormat"></a>

### LogFormat
Формат записей лога.

| Name | Number | Description |
| ---- | ------ | ----------- |
| LOG_FORMAT_UNSPECIFIED | 0 | Не задан; в конфиге не допускается. |
| LOG_FORMAT_TEXT | 1 | key=value, для человека. |
| LOG_FORMAT_JSON | 2 | Одна JSON-запись на строку, для journald и сборщиков логов. |



<a name="dnsmgr-config-v1-LogLevel"></a>

### LogLevel
Уровень логирования.

| Name | Number | Description |
| ---- | ------ | ----------- |
| LOG_LEVEL_UNSPECIFIED | 0 | Не задан; в конфиге не допускается. |
| LOG_LEVEL_DEBUG | 1 | Всё, включая каждый RPC. |
| LOG_LEVEL_INFO | 2 | Изменения состояния и внешние изменения файла. |
| LOG_LEVEL_WARN | 3 | Только предупреждения и ошибки. |
| LOG_LEVEL_ERROR | 4 | Только ошибки. |



<a name="dnsmgr-config-v1-Role"></a>

### Role
Роль узла в кластере.

| Name | Number | Description |
| ---- | ------ | ----------- |
| ROLE_UNSPECIFIED | 0 | Не задана; в конфиге недопустима. |
| ROLE_STANDALONE | 1 | Узел без кластера. |
| ROLE_PRIMARY | 2 | Главный: выполняет запись и рассылает состояние ведомым. |
| ROLE_FOLLOWER | 3 | Ведомый: пересылает запись главному и принимает его состояние. |


 

 

 



## Scalar Value Types

| .proto Type | Notes | C++ | Java | Python | Go | C# | PHP | Ruby |
| ----------- | ----- | --- | ---- | ------ | -- | -- | --- | ---- |
| <a name="double" /> double |  | double | double | float | float64 | double | float | Float |
| <a name="float" /> float |  | float | float | float | float32 | float | float | Float |
| <a name="int32" /> int32 | Uses variable-length encoding. Inefficient for encoding negative numbers – if your field is likely to have negative values, use sint32 instead. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="int64" /> int64 | Uses variable-length encoding. Inefficient for encoding negative numbers – if your field is likely to have negative values, use sint64 instead. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="uint32" /> uint32 | Uses variable-length encoding. | uint32 | int | int/long | uint32 | uint | integer | Bignum or Fixnum (as required) |
| <a name="uint64" /> uint64 | Uses variable-length encoding. | uint64 | long | int/long | uint64 | ulong | integer/string | Bignum or Fixnum (as required) |
| <a name="sint32" /> sint32 | Uses variable-length encoding. Signed int value. These more efficiently encode negative numbers than regular int32s. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="sint64" /> sint64 | Uses variable-length encoding. Signed int value. These more efficiently encode negative numbers than regular int64s. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="fixed32" /> fixed32 | Always four bytes. More efficient than uint32 if values are often greater than 2^28. | uint32 | int | int | uint32 | uint | integer | Bignum or Fixnum (as required) |
| <a name="fixed64" /> fixed64 | Always eight bytes. More efficient than uint64 if values are often greater than 2^56. | uint64 | long | int/long | uint64 | ulong | integer/string | Bignum |
| <a name="sfixed32" /> sfixed32 | Always four bytes. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="sfixed64" /> sfixed64 | Always eight bytes. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="bool" /> bool |  | bool | boolean | boolean | bool | bool | boolean | TrueClass/FalseClass |
| <a name="string" /> string | A string must always contain UTF-8 encoded or 7-bit ASCII text. | string | String | str/unicode | string | string | string | String (UTF-8) |
| <a name="bytes" /> bytes | May contain any arbitrary sequence of bytes. | string | ByteString | str | []byte | ByteString | string | String (ASCII-8BIT) |

