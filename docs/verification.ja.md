# 検証の内容と結果

[English](verification.md) | [README](../README.ja.md)

go-treeshake は「サイズを減らしても動作を変えない」ことが前提です。このページでは、それをどう確かめているかと、
Go のバージョンごとの結果をまとめます。手順を再現するスクリプトとテストはリポジトリに含まれています。

| 検証 | 場所 | 内容 |
|---|---|---|
| ユニットテスト | `go test ./...` | 各解析・書き換え・ファイル形式・CLI、リンカのキャッシュを並行して初回作成する場合 |
| 回帰テスト | `scripts/verify.sh` | `testdata/` の各プログラムを通常ビルドと go-treeshake ビルド（27 通りのオプションの組み合わせ）で作り、両方を実行して出力を比較 |
| クロスビルド | `scripts/cross.sh` | windows / darwin / js/wasm / wasip1 でサイズを比較。wasm は Node.js で実行して出力を比較 |
| 標準ライブラリ網羅 | `test/stdsweep` | 全パッケージの blank import で、サイズと実行結果を比較 |
| テストでの検証 | `go-treeshake test`、`testdata/apptests` | 本番の削除をテストバイナリに適用、reflect の計測、起動時のシステムコール比較 |
| サードパーティのモジュール | `scripts/verify-deps.sh`、`testdata/thirdparty` | module cache にある cobra、logrus、prometheus、x/text、grpc: サイズ、出力、モジュール情報 |
| go-treeshake 自身 | `scripts/verify-self.sh` | 自分のパッケージに `go-treeshake test`。go-treeshake でビルドした go-treeshake が同じプランを書くこと |
| 上記すべてを Go のバージョンごとに | `scripts/verify-matrix.sh` | |

## 検証環境

| | |
|---|---|
| Go | **go1.27.5** と **go1.28rc1**（go.dev/dl の linux/amd64 版、`GOTOOLCHAIN=local`）。開発は go1.27.1 |
| OS | Ubuntu 26.10、Linux 7.3.0-15-generic、x86_64（AMD Ryzen AI 9 365、20 スレッド） |
| WebAssembly の実行 | Node.js v24.19.0（js/wasm は `wasm_exec_node.js`、wasip1 は `node:wasi`） |
| システムコールの記録 | strace 7.0 |
| go-treeshake | 検証対象のツールチェーンと同じ Go でビルド |

すべて `scripts/verify-matrix.sh go1.27.5 go1.28rc1` で再現できます（ツールチェーンは
`go install golang.org/dl/<version>@latest && <version> download` で入れたもの）。CI（`.github/workflows/verify.yml`）では
ユニットテスト、回帰テスト、サードパーティのモジュールの確認、go-treeshake 自身での確認を Linux・Windows・macOS で実行します。

## まとめ

| | Go 1.27.5 | Go 1.28rc1 |
|---|---|---|
| ユニットテスト | すべて成功 | すべて成功 |
| 回帰テスト（`scripts/verify.sh`） | 27 / 27 出力同一 | 27 / 27 出力同一 |
| 標準ライブラリ網羅 | 179 / 179 動作同一 | 183 / 183 動作同一 |
| wasm の実行（js/wasm、wasip1） | 10 / 10 出力同一 | 10 / 10 出力同一 |
| `testdata/apptests` での `go-treeshake test` | 回帰なし | 回帰なし |
| サードパーティのモジュール（`scripts/verify-deps.sh`） | 5 / 5 出力・モジュール情報とも同一 | 5 / 5 出力・モジュール情報とも同一 |
| go-treeshake 自身での `go-treeshake test` | 13 パッケージ、回帰なし、システムコールの差なし | 13 パッケージ、回帰なし、システムコールの差なし |
| go-treeshake でビルドした go-treeshake | 同じプラン、同じモジュール情報 | 同じプラン、同じモジュール情報 |

## 配布設定での結果（`-ldflags="-s -w"`、オプションなし）

README に載せている数値です。両方に `-ldflags="-s -w"` を付け、go-treeshake はオプションなし（既定）で実行しました。
すべて元と同じ動作です。

| プログラム | Go 1.27.5: `go build` → `go-treeshake build` | Go 1.28rc1: `go build` → `go-treeshake build` |
|---|---:|---:|
| hello (`testdata/hello`) | 1,515,680 → 1,183,904 (-21.9%) | 1,470,624 → 1,204,384 (-18.1%) |
| cli (`testdata/cli`) | 3,285,152 → 2,433,184 (-25.9%) | 3,231,904 → 2,367,648 (-26.7%) |
| `import _ "net/http"` + `print("hello")` | 3,612,935 → 1,810,695 (-49.9%) | 3,551,519 → 1,855,775 (-47.8%) |
| rpcdemo (`testdata/rpcdemo`) | 6,070,535 → 3,109,127 (-48.8%) | 5,992,735 → 3,100,959 (-48.2%) |
| httpjson (`testdata/httpjson`) | 7,213,319 → 7,012,615 (-2.8%) | 7,209,247 → 7,016,735 (-2.7%) |

`-fips-inits` も付けると、`import _ "net/http"` は Go 1.27.1 で 1,392,903 バイト（-61.3%）です（新しいバージョンでは再測定していません）。

Go 1.28rc1 では hello で削れる量が少し減ります。go-treeshake をかけたあとの runtime が約 16KB 大きく（`releaseWaitingG`、
`unpinObjects`、`sweepDebt`、`captureMProfMetrics`、`xRegs` 関連などの新しいコード）、元の hello も fmt まわりが軽くなっていて
削る対象が少ないためです。ツールチェーンの違いで、go-treeshake の判断が変わったわけではありません。

## 回帰テスト

`scripts/verify.sh`（`-s -w` なし）。すべてのケースで元のビルドと出力が一致しました。各ケースは明記した変換だけを有効にした
結果で、「既定」はオプションなし、「初期化子の削除のみ」はすべての特殊化を止めた結果です。

| ケース | Go 1.27.5 | | Go 1.28rc1 | |
|---|---:|---:|---:|---:|
| **hello,（既定）** | 2,346,636 → 1,856,374 | -20.89% | 2,325,216 → 1,926,365 | -17.15% |
| **cli,（既定）** (fmt skipped automatically) | 4,919,821 → 3,646,868 | -25.87% | 4,919,369 → 3,623,212 | -26.35% |
| **rpcdemo,（既定）** | 8,927,805 → 4,596,981 | -48.51% | 8,923,062 → 4,664,224 | -47.73% |
| **tmpl,（既定）** | 6,411,457 → 5,197,921 | -18.93% | 6,319,467 → 4,918,911 | -22.16% |
| hello（初期化子の削除のみ） | 2,346,636 → 2,306,994 | -1.69% | 2,325,216 → 2,281,667 | -1.87% |
| httpjson （net/http のサーバとクライアント、JSON）（初期化子の削除のみ） | 10,612,337 → 10,458,089 | -1.45% | 10,727,774 → 10,574,825 | -1.43% |
| cli （flag、regexp、text/template、time、unicode）（初期化子の削除のみ） | 4,919,821 → 4,647,399 | -5.54% | 4,919,369 → 4,689,495 | -4.67% |
| tlsdemo （x509 の生成、TLS ハンドシェイク）（初期化子の削除のみ） | 7,715,898 → 7,662,430 | -0.69% | 7,721,520 → 7,667,545 | -0.70% |
| imagedemo （png/gif/jpeg の登録とデコード）（初期化子の削除のみ） | 3,044,532 → 3,001,641 | -1.41% | 2,999,888 → 2,951,474 | -1.61% |
| fmtcases （fmt の境界値 75 行）（初期化子の削除のみ） | 2,394,593 → 2,352,188 | -1.77% | 2,374,301 → 2,330,493 | -1.85% |
| tmpl （テンプレートからのメソッド呼び出し、html/template、embed、ParseFS、Delims）（初期化子の削除のみ） | 6,411,457 → 6,237,170 | -2.72% | 6,319,467 → 6,142,738 | -2.80% |
| tmpldyn （実行時に決まるテンプレート）（初期化子の削除のみ） | 4,350,550 → 4,078,240 | -6.26% | 4,324,795 → 4,088,097 | -5.47% |
| rpcdemo （net/rpc のサーバとクライアント）（初期化子の削除のみ） | 8,927,805 → 5,834,787 | -34.64% | 8,923,062 → 5,857,349 | -34.36% |
| rpcmiss （`reflect.Value.Set` 経由でサービスを登録）（初期化子の削除のみ） | 8,917,065 → 5,812,596 | -34.81% | 8,916,434 → 5,834,846 | -34.56% |
| hello（fmt）| 2,346,636 → 2,021,728 | -13.85% | 2,325,216 → 2,093,534 | -9.96% |
| cli（fmt を強制） | 4,919,821 → 4,649,255 | -5.50% | 4,919,369 → 4,691,263 | -4.64% |
| fmtcases（fmt）| 2,394,593 → 2,341,169 | -2.23% | 2,374,301 → 2,319,714 | -2.30% |
| cli（template）| 4,919,821 → 3,802,929 | -22.70% | 4,919,369 → 3,776,585 | -23.23% |
| tmpl（template）| 6,411,457 → 5,352,494 | -16.52% | 6,319,467 → 5,070,708 | -19.76% |
| tmpldyn（template。理由を出して不適用） | 4,350,550 → 4,078,240 | -6.26% | 4,324,795 → 4,088,097 | -5.47% |
| rpcdemo（reflect）| 8,927,805 → 4,752,853 | -46.76% | 8,923,062 → 4,817,208 | -46.01% |
| rpcmiss（reflect。保守的な許可リスト） | 8,917,065 → 5,139,833 | -42.36% | 8,916,434 → 5,227,233 | -41.38% |
| tmpldyn（reflect）| 4,350,550 → 3,657,117 | -15.94% | 4,324,795 → 3,723,016 | -13.91% |
| hello（runtime）| 2,346,636 → 2,149,109 | -8.42% | 2,325,216 → 2,132,270 | -8.30% |
| rpcdemo（runtime）| 8,927,805 → 5,674,795 | -36.44% | 8,923,062 → 5,703,365 | -36.08% |
| cli（すべて。fmt を強制） | 4,919,821 → 3,648,484 | -25.84% | 4,919,369 → 3,629,220 | -26.23% |
| rpcdemo（すべて。fmt を強制） | 8,927,805 → 4,597,677 | -48.50% | 8,923,062 → 4,664,984 | -47.72% |

## クロスビルド

`scripts/cross.sh` を既定のオプション（`GOTREESHAKE_FLAGS=""`）で実行。✓ は wasm ビルドを Node.js で実行し、出力が元と同一だった
ことを示します。PE と Mach-O はこの環境では実行できないため、サイズのみ確認しています。

Go 1.27.5:

| ターゲット | hello | cli | imagedemo | httpjson | tlsdemo |
|---|---:|---:|---:|---:|---:|
| linux/amd64 | -20.9% | -25.9% | -6.6% | -2.9% | -2.7% |
| windows/amd64 | -21.3% | -24.7% | -8.8% | -2.6% | -2.5% |
| darwin/arm64 | -18.9% | -23.8% | -6.1% | -2.8% | -2.6% |
| js/wasm | -21.2% ✓ | -26.4% ✓ | -4.9% ✓ | -2.6% ✓ | -2.1% ✓ |
| wasip1/wasm | -21.5% ✓ | -25.7% ✓ | -4.8% ✓ | -2.6% ✓ | -2.1% ✓ |

Go 1.28rc1:

| ターゲット | hello | cli | imagedemo | httpjson | tlsdemo |
|---|---:|---:|---:|---:|---:|
| linux/amd64 | -17.1% | -26.4% | -6.6% | -2.8% | -2.6% |
| windows/amd64 | -16.8% | -24.5% | -7.2% | -2.4% | -2.1% |
| darwin/arm64 | -16.7% | -24.7% | -5.7% | -2.8% | -2.4% |
| js/wasm | -17.2% ✓ | -26.6% ✓ | -5.0% ✓ | -2.6% ✓ | -2.1% ✓ |
| wasip1/wasm | -17.5% ✓ | -26.0% ✓ | -4.9% ✓ | -2.6% ✓ | -2.1% ✓ |

起動時のコストも下がります（`go-treeshake inittrace`、Go 1.27.1 で測定）: cli は init のアロケーションが 166 → 128 回・
23.2KB → 21.7KB、httpjson は 315 → 258 回・38.6KB → 35.0KB。

## 標準ライブラリの blank import 網羅テスト

`import _ "pkg"` と `func main() { print("hello") }` だけのプログラムを、標準ライブラリの import 可能な全パッケージ
（`go list std` から internal・vendor・cmd を除いたもの）について作ります。元のビルドと go-treeshake のビルドを比べ、両方を
実行して出力と終了コードが一致することを確認します（`test/stdsweep`）。

```
GOTREESHAKE_STD_SWEEP=1 go test ./test/stdsweep -timeout 2h -v                       # 既定のオプション
GOTREESHAKE_STD_SWEEP=1 GOTREESHAKE_STD_SWEEP_FLAGS="-fips-inits" go test ./test/stdsweep -timeout 2h -v
```

全文は `test/stdsweep/report/<Go のバージョン>-linux_amd64/<オプション>/stdsweep.md` にあります。*増分* は元の空プログラムとの差、
*残り* は同じオプションで go-treeshake にかけた空プログラムとの差で、import 自体のコストだけを比べています。

| Go | オプション | 計測 | 動作同一 | 空のプログラム（元 → go-treeshake） | 増分の合計 | 抑制率 | go/types 系を除いた抑制率 |
|---|---|---:|---:|---:|---:|---:|---:|
| Go 1.27.5 | 既定 | 179 | 179 | 1,896,039 → 1,735,261 | 99.8 MB → 31.6 MB | **68.3%** | 69.7% |
| Go 1.27.5 | `-fips-inits` | 179 | 179 | 1,896,039 → 1,735,261 | 99.8 MB → 22.7 MB | **77.3%** | 78.9% |
| Go 1.28rc1 | 既定 | 183 | 183 | 1,958,327 → 1,795,534 | 98.0 MB → 38.0 MB | **61.2%** | 67.3% |
| Go 1.28rc1 | `-fips-inits` | 183 | 183 | 1,958,327 → 1,795,526 | 98.0 MB → 28.9 MB | **70.5%** | 77.6% |

`time/tzdata` は、blank import だけだとリンクエラーになる（Go 側の制約）ため計測から外しています。Go 1.28rc1 では
`go/analysis`、`go/types/exportdata`、`simd`、`simd/archsimd` の 4 パッケージが増えています。

Go 1.28rc1 で全体の抑制率が下がっているのは、主に go/types が大きくなった（増分 1.16MB → 2.40MB）うえで、その大半が残るためです
（`Universe` を作る `func init` が残る、既知の制約）。go/types 系（`go/types*`、`go/importer`、`go/analysis`）を除くと、両バージョンの
差は小さく（69.7% / 67.3%、`-fips-inits` 付きで 78.9% / 77.6%）、残りの差は runtime の増加分です。

主なパッケージ（元 → go-treeshake、増分のうち削れた割合）:

| パッケージ | Go 1.27.5 default | Go 1.27.5 `-fips-inits` | Go 1.28rc1 default | Go 1.28rc1 `-fips-inits` |
|---|---:|---:|---:|---:|
| net/http | 5.38 → 2.74 MB (71%) | 5.38 → 2.16 MB (88%) | 5.36 → 2.85 MB (69%) | 5.36 → 2.29 MB (85%) |
| expvar | 7.00 → 2.73 MB (80%) | 7.00 → 2.15 MB (92%) | 6.64 → 2.85 MB (78%) | 6.64 → 2.29 MB (89%) |
| net/http/pprof | 6.97 → 2.73 MB (80%) | 6.97 → 2.15 MB (92%) | 6.97 → 2.85 MB (79%) | 6.97 → 2.29 MB (90%) |
| net/rpc | 6.56 → 3.56 MB (61%) | 6.56 → 2.98 MB (73%) | 6.50 → 3.61 MB (60%) | 6.50 → 3.05 MB (72%) |
| crypto/tls | 4.12 → 2.73 MB (55%) | 4.12 → 2.30 MB (74%) | 3.93 → 2.84 MB (47%) | 3.93 → 2.29 MB (75%) |
| crypto/x509 | 3.74 → 2.62 MB (52%) | 3.74 → 2.25 MB (72%) | 3.59 → 2.78 MB (40%) | 3.59 → 2.22 MB (74%) |
| html/template | 3.44 → 1.76 MB (98%) | 3.44 → 1.76 MB (98%) | 3.39 → 1.83 MB (98%) | 3.39 → 1.83 MB (98%) |
| go/types | 3.05 → 2.73 MB (14%) | 3.05 → 2.73 MB (14%) | 4.36 → 4.07 MB (5%) | 4.36 → 4.07 MB (5%) |
| go/importer | 3.74 → 3.05 MB (29%) | 3.74 → 3.04 MB (29%) | 4.90 → 4.28 MB (16%) | 4.90 → 4.27 MB (16%) |

この網羅テストを作る過程で、次の問題を見つけて直しました（Go 1.27.1 で作業）。

* **グラフに現れない変数**: `var DefaultTransport = &Transport{...}` のように、コンパイラが静的データと「init でフィールドを
  書き込むコード」に分けて生成する変数は、変数自体がどこからも参照されないのでグラフに現れません。それでも初期化コードと
  静的データから辿れるもの（Proxy 関数など）は残っていました。グラフに無いパッケージ変数も未使用として扱うようにしたところ、
  net/http の blank import が 5.36MB → 2.95MB になりました。
* **FIPS モジュールのシンボル種別**: Go 1.24 以降、`crypto/internal/fips140/...` は `STEXTFIPS`/`SNOPTRDATAFIPS` という別の種別です。
  これを init 関数・変数として認識しておらず、FIPS の init が起点扱いになって、そこから辿れるものが誤って生きていると判定されて
  いました。なお FIPS モジュール自身の初期化子（自己テストの登録）は既定では書き換えず、`-fips-inits` で明示的に許可します。
* **非公開型の推論**: `var le = binary.LittleEndian` のように、別パッケージの非公開型を推論している変数は、型名を書けないので
  書き換えられませんでした。型の宣言ファイルに `type Gotreeshake_littleEndian = littleEndian` を足すようにしました。書き換えられない
  候補は差し戻し扱いにします（以前は毎ラウンド再提案されていました）。
* **知識の追加**:
  * タイムゾーンの遅延読み込み（`time.Date` などから `/etc/localtime` を読む）は観測できない
  * fmt が interface 経由で呼ぶ `Error`/`String` は、慣習として副作用を持たない
  * クロージャが捕捉した関数値の呼び出しは、クロージャを作る側で解決する（`http.HandleFunc` → `ServeMux.register` の内部が
    解析できるようになり、expvar は 6.98MB → 2.88MB）
* **悪化させない**: 削るものがほとんど無いパッケージ（container/heap など）では、配置揃えで数十バイト大きくなることがありました。
  結果が元より大きい場合は、元のバイナリをそのまま出力します。

## サードパーティのモジュール

`scripts/verify-deps.sh`: module cache のモジュールを使う `testdata/thirdparty` のプログラムを、`go build`、
`go-treeshake build -no-deps`（module cache には手を付けない。従来の動作）、既定（コピーから書き換える。
[設計](design.ja.md#サードパーティのモジュール)）でビルドし、出力、`go version -m`、バイナリにコピーのパスが残っていないことを確認します。

| プログラム | Go | `go build` | `-no-deps` | default (with modules) | output and `go version -m` |
|---|---|---:|---:|---:|---|
| `import _ "google.golang.org/grpc"` | 1.27.5 | 16,128,906 | 10,816,501 (-32.9%) | 9,880,575 (-38.7%) | same |
| `import _ "google.golang.org/grpc"` | 1.28rc1 | 16,107,644 | 10,875,781 (-32.5%) | 9,963,365 (-38.1%) | same |
| prom (`prometheus/client_golang` counter) | 1.27.5 | 10,270,631 | 6,895,864 (-32.9%) | 6,862,260 (-33.2%) | same |
| prom (`prometheus/client_golang` counter) | 1.28rc1 | 10,056,862 | 6,966,018 (-30.7%) | 6,926,810 (-31.1%) | same |
| cobra (`spf13/cobra` command with a flag) | 1.27.5 | 3,788,235 | 3,221,906 (-14.9%) | 3,222,486 (-14.9%) | same |
| cobra (`spf13/cobra` command with a flag) | 1.28rc1 | 3,764,976 | 3,241,140 (-13.9%) | 3,241,456 (-13.9%) | same |
| logrus (`sirupsen/logrus` logger) | 1.27.5 | 2,989,134 | 2,554,339 (-14.6%) | 2,550,115 (-14.7%) | same |
| logrus (`sirupsen/logrus` logger) | 1.28rc1 | 2,966,112 | 2,537,009 (-14.5%) | 2,537,817 (-14.4%) | same |
| xtext (`x/text` language tags and cases) | 1.27.5 | 2,806,895 | 2,606,560 (-7.1%) | 2,574,268 (-8.3%) | same |
| xtext (`x/text` language tags and cases) | 1.28rc1 | 2,785,607 | 2,590,704 (-7.0%) | 2,553,428 (-8.3%) | same |

これらのライブラリが足す分の多くは残ります。初期化子が実際に使われうる仕事をしているため（cobra や logrus はほとんど生きている）か、
まだ観測できないことを証明できないためです。prometheus の既定のレジストリ（`MustRegister(NewProcessCollector(...), NewGoCollector())`）は
collector の interface 呼び出しに行き着き、CHA ではどの `Collector` 実装も呼ばれうると判断されます。いちばん効くのは gRPC で、
`-no-deps` よりさらに約 0.95MB 減ります。

このために入れた解析の改善（一般的なもので、標準ライブラリにも効きます）:

* functional options（`New(opts ...Option)`）、イテレータ（`for x := range seq(t)`）、非公開フィールドに入った関数、
  単位自身が作ったチャネルを使う goroutine
* ポインタを持てない値は何も指さない: `goautoneg.ParseAccept` は `strconv.ParseFloat` の `float64` を入れたスライスを
  sort しており、その呼び出しの error 側のせいで sort が `strconv` の表への書き込みに見えていた
* `statfs`、`lstat`、`uname` と x/sys/unix の同等のものは読み取り専用のシステムコール

標準ライブラリの網羅テストでは、抑制率が 67.4% → 68.3%（Go 1.27.5）、60.3% → 61.2%（Go 1.28rc1）に上がり、
`testing/quick` と `net/http/httptest` はさらにそれぞれ 0.4〜0.5MB 減りました。

途中で、go-treeshake 自身にかけた `go-treeshake test` が実際のバグを見つけました。リンカはシンボル名の中のパッケージパスを
エスケープします（`gopkg.in/yaml.v3` は `gopkg.in/yaml%2ev3`）。go-treeshake はこれを Go のパッケージパスと比べていたので、
こうしたパッケージの変数はバイナリに無いように見えて未使用扱いになり、事後検証もそれを見逃していました。yaml.v3 の `structMap` が
使われているのに消され、テストバイナリでプランファイルの書き出しが panic しました（`assignment to entry in nil map`）。
vendor したモジュールでは以前から起こりえた問題で、いまはグラフを読むときに名前を戻しています。

## テストと実行時観測による検証（`go-treeshake test`）

```
go-treeshake plan ./cmd/app                                  # 判断をプランに書き出す
go-treeshake test -main ./cmd/app -plan go-treeshake.yaml ./...  # 検証して、結果をプランに書き戻す
```

1. **本番の削除をテストバイナリに適用して、テストを走らせる**: `-main` のプログラムについて決めた削除を、各パッケージのテスト
   バイナリ（`go test -c`）に適用します。テストバイナリは本番と到達範囲が違う（テストコードが本番では未使用の変数を読む）ので、
   テストバイナリにも同じリンカの事後検証をかけ、そこで参照が残る削除だけをそのテストバイナリから外します。元のテストバイナリと
   go-treeshake 版の両方を実行し、元では通るのに go-treeshake 版で落ちるテストを回帰として報告します。text/template の特殊化、
   リフレクションの許可リスト、runtime の削減は本番専用なので、テストバイナリには適用しません。
2. **リフレクションの計測**: go-treeshake が作るテストバイナリには reflect の計測を入れ、`Method`/`MethodByName` で実際に引かれた型を
   集めます。本番の許可リストに無い型は `reflect_extra_types` に追記します。
3. **起動時の比較**（Linux、strace があれば）: 元版と go-treeshake 版の本番プログラムに、init 完了を知らせる印を runtime に入れて
   起動し（`GOTREESHAKE_INIT_MARK=1` のときだけ stderr に出る）、main に入るまでのシステムコールを比べます。メモリ管理や
   スケジューリング由来のもの（mmap、futex、`prctl(PR_SET_VMA)` など）は除き、`write`、`prlimit64 ... set`、`socket` などの状態を
   変える呼び出しの差を強調します。
4. **panic 警告の検証**: 環境（環境変数、引数、ファイル、時刻、乱数）を見ない決定的な初期化子の「may panic」警告は、元の
   プログラムが init を完走すれば当たりません。プランの該当項目に `verified:` を付けます。

`testdata/apptests` での結果:

| | Go 1.27.5 | Go 1.28rc1 |
|---|---|---|
| テストの回帰 | なし | なし |
| テストバイナリに適用した本番の削除 / テストコードが使うため外した削除 | 864 / 664 | 887 / 655 |
| 許可リストに無かったリフレクションの型（計測で発見し、プランに追記） | `calc.Echo`（テストだけが net/rpc に登録） | `calc.Echo` |
| init 中に差があったシステムコール | `fcntl F_GETFL` 3 → 2 回（使われない `os.Stdin` を作らなくなったため。読み取りのみ） | 同じ |
| 検証済みにした `may panic` 警告 | 10 | 9 |

go-treeshake 自身（`-main ./cmd/go-treeshake ./...`、`scripts/verify-self.sh`）では、両バージョンとも 13 パッケージのテストが
すべて通り、init 中のシステムコールにも差はありませんでした。依存（x/tools、x/mod、x/arch、yaml.v3）は module cache のもので、
これも書き換えています。

この仕組みで実際に見つけて直した問題（Go 1.27.1 で作業）: gob は `var tReserved1 = bootstrapType(...)` の中で通し番号（`nextId`）を
進めます。本番では gob ごと未使用なので、どちらも消せます。ところがテストバイナリでは `nextId` が使われ、`tReserved1` 自体は誰も
参照しません。事後検証は「初期化子が名前を付けている変数」しか見ていなかったので、これをすり抜けて gob の init が panic しました。
いまは、初期化子が**書き込むすべての未使用変数**（他パッケージのカウンタや登録先を含む）がバイナリから消えたかを、本番でも
テストバイナリでも確かめます。

Go 1.28rc1 の検証で見つけたこと: Go 1.28 の標準ライブラリは、古い Go の `go/parser` では読めない新しい構文（`f(x, {})`）を
使っています。go-treeshake は標準ライブラリを、自分をビルドした Go の `go/parser`・`go/types` で解析するので、ツールチェーンと
同じかそれより新しい Go でビルドされている必要があります。起動時にこれを確認し、入れ直し方を示して止まるようにしました。

名前の変更の際に見つけたこと: 空のキャッシュに複数の go-treeshake が同時にパッチ版リンカを作ると、片方が失敗することが
ありました（`rename .../link.tmp: no such file or directory`）。プロセスごとの作業ディレクトリでビルドし、完成品を原子的に
置くようにしました（ユニットテストあり）。

注意点:

* テストで確かめられるのは、テストが通る経路だけです。テストは削除の根拠にはせず、判断の検証にだけ使います。
* Go は module cache（`GOMODCACHE`）にあるファイルの overlay を禁止しているので、サードパーティの依存パッケージは書き換え
  られません（初期化子の削除対象外）。`go mod vendor` した依存は書き換えられます。
