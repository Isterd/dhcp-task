# Protocol Documentation
<a name="top"></a>

## Table of Contents

- [dnsmgr/v1/dns.proto](#dnsmgr_v1_dns-proto)
    - [AddServersRequest](#dnsmgr-v1-AddServersRequest)
    - [AddServersResponse](#dnsmgr-v1-AddServersResponse)
    - [DnsServer](#dnsmgr-v1-DnsServer)
    - [DnsState](#dnsmgr-v1-DnsState)
    - [ListServersRequest](#dnsmgr-v1-ListServersRequest)
    - [ListServersResponse](#dnsmgr-v1-ListServersResponse)
    - [NodeState](#dnsmgr-v1-NodeState)
    - [RemoveServersRequest](#dnsmgr-v1-RemoveServersRequest)
    - [RemoveServersResponse](#dnsmgr-v1-RemoveServersResponse)
  
    - [Role](#dnsmgr-v1-Role)
    - [SyncStatus](#dnsmgr-v1-SyncStatus)
  
    - [DnsReadService](#dnsmgr-v1-DnsReadService)
    - [DnsWriteService](#dnsmgr-v1-DnsWriteService)
  
- [dnsmgr/v1/cluster.proto](#dnsmgr_v1_cluster-proto)
    - [GetStateRequest](#dnsmgr-v1-GetStateRequest)
    - [GetStateResponse](#dnsmgr-v1-GetStateResponse)
    - [PushStateRequest](#dnsmgr-v1-PushStateRequest)
    - [PushStateResponse](#dnsmgr-v1-PushStateResponse)
    - [ReplicatedState](#dnsmgr-v1-ReplicatedState)
  
    - [ClusterService](#dnsmgr-v1-ClusterService)
  
- [dnsmgr/v1/error_reason.proto](#dnsmgr_v1_error_reason-proto)
    - [ErrorReason](#dnsmgr-v1-ErrorReason)
  
- [Scalar Value Types](#scalar-value-types)



<a name="dnsmgr_v1_dns-proto"></a>
<p align="right"><a href="#top">Top</a></p>

## dnsmgr/v1/dns.proto



<a name="dnsmgr-v1-AddServersRequest"></a>

### AddServersRequest
Запрос на добавление серверов.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| servers | [DnsServer](#dnsmgr-v1-DnsServer) | repeated | Добавляемые серверы, от одного до трёх. Повтор адреса внутри запроса отклоняется с SERVER_ALREADY_EXISTS. |






<a name="dnsmgr-v1-AddServersResponse"></a>

### AddServersResponse
Ответ на AddServers.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| state | [DnsState](#dnsmgr-v1-DnsState) |  | Состояние после добавления. |






<a name="dnsmgr-v1-DnsServer"></a>

### DnsServer
DNS-сервер (строка nameserver в resolv.conf).


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| address | [string](#string) |  | IPv4 или IPv6 адрес; для IPv6 допускается zone id (fe80::1%eth0). Сервер дополнительно нормализует адрес через net/netip. |






<a name="dnsmgr-v1-DnsState"></a>

### DnsState
Состояние DNS-серверов узла: что задал пользователь и что фактически
в resolv.conf. Одна модель для ответов на чтение и запись.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| desired | [DnsServer](#dnsmgr-v1-DnsServer) | repeated | Список, заданный пользователем (источник правды сервиса), в порядке опроса. |
| applied | [DnsServer](#dnsmgr-v1-DnsServer) | repeated | Nameserver&#39;ы, фактически записанные в resolv.conf на момент observed_at, в порядке файла; включая адреса после третьего, которые glibc игнорирует. |
| status | [SyncStatus](#dnsmgr-v1-SyncStatus) |  | Статус синхронизации desired и resolv.conf. |
| status_reason | [string](#string) |  | Почему статус не IN_SYNC; пусто для IN_SYNC без замечаний. |
| generation | [uint64](#uint64) |  | Поколение desired; растёт на каждую успешную запись. 0 — desired ещё не задан. |
| last_external_change_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | Когда resolv.conf последний раз изменили не через dnsmgrd (с момента старта сервиса); не задано, если изменений не было. |
| observed_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | Когда resolv.conf прочитан для этого ответа. |






<a name="dnsmgr-v1-ListServersRequest"></a>

### ListServersRequest
Запрос списка серверов.






<a name="dnsmgr-v1-ListServersResponse"></a>

### ListServersResponse
Ответ на ListServers.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| state | [DnsState](#dnsmgr-v1-DnsState) |  | Текущее состояние DNS на узле, который ответил. |
| nodes | [NodeState](#dnsmgr-v1-NodeState) | repeated | Все известные узлу узлы кластера, включая его самого, в порядке конфига. Пусто, если узел работает без кластера (role standalone). |






<a name="dnsmgr-v1-NodeState"></a>

### NodeState
Состояние одного узла кластера, каким его видит ответивший узел.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| node_id | [string](#string) |  | Идентификатор узла (node_id из его конфига). |
| role | [Role](#dnsmgr-v1-Role) |  | Роль узла в кластере. |
| reachable | [bool](#bool) |  | Ответил ли узел на запрос состояния. Для самого ответившего узла — всегда true. |
| state | [DnsState](#dnsmgr-v1-DnsState) |  | Состояние DNS узла; пусто, если reachable = false. |






<a name="dnsmgr-v1-RemoveServersRequest"></a>

### RemoveServersRequest
Запрос на удаление серверов.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| servers | [DnsServer](#dnsmgr-v1-DnsServer) | repeated | Удаляемые серверы, от одного до трёх. |






<a name="dnsmgr-v1-RemoveServersResponse"></a>

### RemoveServersResponse
Ответ на RemoveServers.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| state | [DnsState](#dnsmgr-v1-DnsState) |  | Состояние после удаления. |





 


<a name="dnsmgr-v1-Role"></a>

### Role
Роль узла в кластере.

| Name | Number | Description |
| ---- | ------ | ----------- |
| ROLE_UNSPECIFIED | 0 | Не задана; сервер её не возвращает. |
| ROLE_STANDALONE | 1 | Узел без кластера: пишет сам и ни с кем не синхронизируется. |
| ROLE_PRIMARY | 2 | Главный: единственный узел кластера, который выполняет запись и рассылает состояние ведомым. |
| ROLE_FOLLOWER | 3 | Ведомый: пересылает запись главному и принимает его состояние. |



<a name="dnsmgr-v1-SyncStatus"></a>

### SyncStatus
Статус синхронизации desired и resolv.conf на этом узле.

| Name | Number | Description |
| ---- | ------ | ----------- |
| SYNC_STATUS_UNSPECIFIED | 0 | Не задан; сервер его не возвращает. |
| SYNC_STATUS_IN_SYNC | 1 | Nameserver&#39;ы в файле совпадают с desired (с учётом порядка). |
| SYNC_STATUS_DRIFTED | 2 | Файл расходится с desired: другие серверы, больше трёх строк, некорректная строка или незавершённое применение. Подробности в status_reason. |
| SYNC_STATUS_UNKNOWN | 3 | Состояние нельзя определить: файла нет, он не читается или desired ещё не задан. |
| SYNC_STATUS_UNMANAGED | 4 | resolv.conf — симлинк: файлом управляет другая подсистема (systemd-resolved, resolvconf, NetworkManager); сервис в него не пишет. |


 

 


<a name="dnsmgr-v1-DnsReadService"></a>

### DnsReadService
Чтение настроек DNS. Доступно и тогда, когда запись невозможна
(например, недоступен резервный диск).

| Method Name | Request Type | Response Type | Description |
| ----------- | ------------ | ------------- | ------------|
| ListServers | [ListServersRequest](#dnsmgr-v1-ListServersRequest) | [ListServersResponse](#dnsmgr-v1-ListServersResponse) | Возвращает desired, перечитанные на этот вызов nameserver&#39;ы из resolv.conf (applied) и статус синхронизации. |


<a name="dnsmgr-v1-DnsWriteService"></a>

### DnsWriteService
Изменение списка DNS-серверов. Каждый вызов атомарен: применяются
все адреса запроса или ни один. Изменение сохраняется в основную и
резервную копии до ответа, затем применяется к resolv.conf.

| Method Name | Request Type | Response Type | Description |
| ----------- | ------------ | ------------- | ------------|
| AddServers | [AddServersRequest](#dnsmgr-v1-AddServersRequest) | [AddServersResponse](#dnsmgr-v1-AddServersResponse) | Добавляет серверы в конец desired в порядке запроса. Ошибки: SERVER_ALREADY_EXISTS, TOO_MANY_SERVERS, BACKUP_UNAVAILABLE, RESOLV_CONF_UNMANAGED, APPLY_FAILED, STATE_CORRUPTED; в кластере также PRIMARY_UNAVAILABLE и NOT_PRIMARY. На ведомом запрос пересылается главному, и ответ — ответ главного. |
| RemoveServers | [RemoveServersRequest](#dnsmgr-v1-RemoveServersRequest) | [RemoveServersResponse](#dnsmgr-v1-RemoveServersResponse) | Удаляет серверы из desired. Ошибки: SERVER_NOT_FOUND, BACKUP_UNAVAILABLE, RESOLV_CONF_UNMANAGED, APPLY_FAILED, STATE_CORRUPTED; в кластере также PRIMARY_UNAVAILABLE и NOT_PRIMARY. На ведомом запрос пересылается главному. |

 



<a name="dnsmgr_v1_cluster-proto"></a>
<p align="right"><a href="#top">Top</a></p>

## dnsmgr/v1/cluster.proto



<a name="dnsmgr-v1-GetStateRequest"></a>

### GetStateRequest
Запрос GetState.






<a name="dnsmgr-v1-GetStateResponse"></a>

### GetStateResponse
Ответ GetState.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| node_id | [string](#string) |  | Идентификатор узла. |
| role | [Role](#dnsmgr-v1-Role) |  | Роль узла. |
| state | [ReplicatedState](#dnsmgr-v1-ReplicatedState) |  | Desired узла с поколением. |
| local | [DnsState](#dnsmgr-v1-DnsState) |  | Статус resolv.conf этого узла. |






<a name="dnsmgr-v1-PushStateRequest"></a>

### PushStateRequest
Запрос PushState.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| state | [ReplicatedState](#dnsmgr-v1-ReplicatedState) |  | Состояние главного после записи. |






<a name="dnsmgr-v1-PushStateResponse"></a>

### PushStateResponse
Ответ PushState.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| accepted | [bool](#bool) |  | Принято ли состояние; false, если generation не больше локального. |
| local_generation | [uint64](#uint64) |  | Поколение ведомого после обработки запроса. |






<a name="dnsmgr-v1-ReplicatedState"></a>

### ReplicatedState
Desired, как его записал главный.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| generation | [uint64](#uint64) |  | Поколение desired; задаёт порядок: новее то, у чего generation больше. |
| node_id | [string](#string) |  | Узел, сделавший запись (всегда главный). |
| updated_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | Когда главный сделал запись. |
| servers | [string](#string) | repeated | Серверы в порядке опроса. |
| apply_empty | [bool](#bool) |  | Пустой desired получен явным удалением последнего DNS; можно применить после рестарта. |





 

 

 


<a name="dnsmgr-v1-ClusterService"></a>

### ClusterService
Внутренний сервис для обмена состоянием между узлами кластера.
Слушает отдельный адрес cluster.listen. Не предназначен для клиентов:
dnsctl его не использует.

| Method Name | Request Type | Response Type | Description |
| ----------- | ------------ | ------------- | ------------|
| PushState | [PushStateRequest](#dnsmgr-v1-PushStateRequest) | [PushStateResponse](#dnsmgr-v1-PushStateResponse) | Главный отправляет ведомому новое состояние после записи. Ведомый принимает его, только если generation больше своего. Ошибки: NOT_PRIMARY (узел не ведомый), BACKUP_UNAVAILABLE, TOO_MANY_SERVERS, STATE_CORRUPTED. |
| GetState | [GetStateRequest](#dnsmgr-v1-GetStateRequest) | [GetStateResponse](#dnsmgr-v1-GetStateResponse) | Текущее состояние узла: desired с generation и локальный статус. Других узлов не опрашивает. |

 



<a name="dnsmgr_v1_error_reason-proto"></a>
<p align="right"><a href="#top">Top</a></p>

## dnsmgr/v1/error_reason.proto


 


<a name="dnsmgr-v1-ErrorReason"></a>

### ErrorReason
Причина ошибки. Передаётся в google.rpc.ErrorInfo.reason
(ErrorInfo.domain = &#34;dnsmgr.yadro.com&#34;). Значения без префикса
ERROR_REASON_, потому что ErrorInfo.reason по AIP-193 — это
UPPER_SNAKE_CASE-идентификатор, стабильный и понятный без enum.

| Name | Number | Description |
| ---- | ------ | ----------- |
| ERROR_REASON_UNSPECIFIED | 0 | Не задана. |
| SERVER_ALREADY_EXISTS | 1 | Адрес уже есть в desired или повторён в запросе. |
| SERVER_NOT_FOUND | 2 | Адреса нет в desired. |
| TOO_MANY_SERVERS | 3 | Итоговый список длиннее max_servers. |
| BACKUP_UNAVAILABLE | 4 | Резервная копия недоступна; запись отклонена или откатана компенсирующей записью. |
| RESOLV_CONF_UNMANAGED | 5 | resolv.conf — симлинк, им управляет другая подсистема. |
| APPLY_FAILED | 6 | Состояние сохранено, но применить его к resolv.conf не удалось; сервис повторит попытку. ErrorInfo.metadata[&#34;generation&#34;] — номер сохранённой версии. |
| STATE_CORRUPTED | 7 | Копии состояния разошлись и не удалось их выровнять; запись заблокирована до перезапуска сервиса. |
| PRIMARY_UNAVAILABLE | 8 | Запись не выполнена: ведомый не смог отправить её главному, или главный после старта ещё не опросил ведомых. Состояние не изменилось. |
| NOT_PRIMARY | 9 | Запрос невозможен в роли этого узла: состояние прислали узлу, который не ведомый, или запись пришла на межузловой порт ведомого. |


 

 

 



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

