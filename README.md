# go-strip

Go のパッケージ初期化（`init()` と、パッケージ変数の初期化式）のうち「結果を誰も使っていない」ものを見つけて取り除き、
それらからしか参照されていないコード・DATA/BSS・rodata をリンカにまとめて捨てさせるツールです。
ELF / PE / Mach-O / wasm（js, wasip1）のすべてに対応します。

```
go install github.com/shibukawa/go-strip/cmd/go-strip@latest

go-strip build   -o app ./cmd/app          # 解析 → 書き換え → 再ビルド（特殊化はすべて既定で有効）
go-strip build   -no-reflect -o app ./cmd/app   # 個別にオプトアウト: -no-fmt / -no-template / -no-reflect / -no-runtime
go-strip build   -fips-inits -o app ./cmd/app   # FIPS 140 モジュールの初期化子も削除（オプトイン）
go-strip build   -o app -- -ldflags "-s -w" ./cmd/app   # go build のフラグは -- の後に
go-strip analyze -v ./cmd/app              # 判定理由を全部表示（ビルド成果物なし）

go-strip plan ./cmd/app                    # 削除候補をすべて go-strip.yaml に書き出す
go-strip build -plan go-strip.yaml -o app ./cmd/app   # プランに従う（action: keep でオプトアウト）

go-strip inspect app                       # バイナリ単体の解析（ELF/PE/Mach-O/wasm）
go-strip diff    app.orig app              # パッケージ別サイズ差分
go-strip patch   -disable unicode.init -o app2 app   # 実行時に特定の init を飛ばす
go-strip inittrace ./app                   # GODEBUG=inittrace=1 で init のコストを集計
go-strip reflect-trace ./cmd/app -- args   # リフレクションで実際に引かれた型を記録してプランに追加
go-strip test -main ./cmd/app -plan go-strip.yaml ./...  # テスト・計測・起動時比較で判断を検証
```

初期化子の削除に加えて、次の変換が**既定で有効**です。不要なら `-no-<名前>`（`--no-fmt` でも可）か、プランファイルで止めます。
優先順位は「コマンドラインで明示したフラグ > プランファイル > 既定値」です。

| 変換 | 既定 | 適用条件 |
|---|---|---|
| `fmt`（fmt 呼び出しの特殊化） | 有効 | 既定では fmt が丸ごと消える見込みのときだけ（メインモジュールの fmt 参照をすべて書き換えられ、ほかに fmt を import するパッケージがない）。`-fmt` を明示すると常に適用 |
| `template`（text/template の特殊化） | 有効 | プログラムのテンプレートがすべてビルド時に分かるときだけ |
| `reflect`（リフレクションの許可リスト） | 有効 | 非定数の `Method`/`MethodByName` が到達可能なときだけ。最終リンクにパッチ版リンカを使う |
| `runtime`（runtime の削減） | 有効 | 有効化関数がバイナリに無いと証明できた機能だけ |
| `fips-inits` | **無効**（オプトイン） | `GODEBUG=fips140=on` での自己テストが走らなくなるため |

Go 1.27 で開発・検証しています。パッチを当てたリンカはインストール済みの GOROOT のソースからビルドするので、
アンカー文字列が一致すれば他のバージョンでも動くはずです。

## 結果

`scripts/verify.sh`（linux/amd64、元バイナリと出力を比較、27 パターンすべて同一）。各行は、明記した変換だけを有効にした結果で、「既定」はオプションなしの結果です:

| プログラム | 元 | go-strip | 差 | 出力 |
|---|---:|---:|---:|---|
| hello（既定） | 2,342,612 | 1,856,046 | **-20.77%** | 同一 |
| cli（既定。fmt は自動で見送り） | 4,914,685 | 3,642,584 | **-25.88%** | 同一 |
| rpcdemo（既定） | 8,910,053 | 4,591,843 | **-48.46%** | 同一 |
| tmpl（既定） | 6,395,639 | 5,184,963 | **-18.93%** | 同一 |
| hello（初期化子の削除のみ） | 2,342,612 | 2,302,698 | -1.70% | 同一 |
| hello `-fmt` | 2,342,612 | 2,021,504 | **-13.71%** | 同一 |
| cli (flag, regexp, text/template, time, unicode) | 4,914,685 | 4,642,079 | **-5.55%** | 同一 |
| httpjson (net/http サーバ＋クライアント, JSON) | 10,554,173 | 10,403,480 | -1.43% | 同一 |
| tlsdemo (x509 生成, TLS ハンドシェイク) | 7,679,797 | 7,624,686 | -0.72% | 同一 |
| imagedemo (png/gif/jpeg 登録・デコード) | 3,040,252 | 2,997,297 | -1.41% | 同一 |
| fmtcases (fmt の境界値 75 行) `-fmt` | 2,390,673 | 2,340,673 | -2.09% | 同一 |
| cli `-template` | 4,914,685 | 3,797,381 | **-22.73%** | 同一 |
| tmpl（テンプレートからメソッド呼び出し、html/template、embed、ParseFS、Delims）`-template` | 6,395,639 | 5,341,104 | **-16.49%** | 同一 |
| tmpldyn（実行時に決まるテンプレート）`-template` | 4,350,206 | 4,073,344 | -6.36% | 同一（特殊化は理由を出して不適用） |
| tmpldyn `-reflect` | 4,350,206 | 3,656,277 | **-15.95%** | 同一 |
| rpcdemo（net/rpc サーバ＋クライアント） | 8,910,053 | 5,828,294 | **-34.59%** | 同一 |
| rpcdemo `-reflect` | 8,910,053 | 4,744,040 | **-46.76%** | 同一 |
| hello `-runtime` | 2,342,612 | 2,148,717 | -8.28% | 同一 |
| rpcdemo `-fmt -template -reflect -runtime` | 8,910,053 | 4,592,427 | **-48.46%** | 同一 |
| rpcmiss（`reflect.Value.Set` 経由で登録）`-reflect` | 8,898,169 | 5,130,228 | -42.35% | 同一（保守的な許可リスト） |

`scripts/cross.sh`（同じプログラムをクロスビルド。wasm は Node.js で実行して出力を比較。下表は後述の改善より前の測定値）:

| target | hello | cli | imagedemo | httpjson | tlsdemo |
|---|---:|---:|---:|---:|---:|
| windows/amd64 (PE) | -4.60% | -3.40% | -3.84% | -1.12% | -0.50% |
| darwin/arm64 (Mach-O) | -0.77% | -5.85% | -0.62% | -1.28% | -0.76% |
| js/wasm | -1.02% ✓ | -5.61% ✓ | -0.61% ✓ | -1.44% ✓ | -0.56% ✓ |
| wasip1/wasm | -0.61% ✓ | -5.68% ✓ | -0.51% ✓ | -1.45% ✓ | -0.56% ✓ |

`-template` 付き（cli / tmpl）: windows/amd64 -21.5% / -16.2%、darwin/arm64 -20.9% / -15.9%、
js/wasm -23.9% ✓ / -17.6% ✓、wasip1/wasm -23.3% ✓ / -17.0% ✓。

`-reflect` 付き（rpcdemo / tmpldyn）: windows/amd64 -29.6% / -14.5%、darwin/arm64 -29.4% / -13.8%、
js/wasm -42.0% ✓ / -17.2% ✓、wasip1/wasm -41.4% ✓ / -17.2% ✓。

✓ = 実行結果が元のバイナリと同一。PE と Mach-O はこの環境では実行できないため、サイズのみ確認しています（実行時パッチの書き込みは `inspect` で確認）。

起動時コストも下がります（`go-strip inittrace`）: cli は init のアロケーションが 166→128 回・23.2KB→21.7KB、
httpjson は 315→258 回・38.6KB→35.0KB。

## 標準ライブラリの blank import 網羅テスト

`import _ "pkg"` と `func main() { print("hello") }` だけのプログラムを、標準ライブラリの import 可能な全パッケージ
（`go list std` から internal・vendor・cmd を除いた 180 個）について作ります。元のビルドと go-strip のビルドを比べ、
両方を実行して出力と終了コードが一致することを確認します（`test/stdsweep`）。

```
GOSTRIP_STD_SWEEP=1 GOSTRIP_STD_SWEEP_FLAGS="-reflect -template -runtime" go test ./test/stdsweep -timeout 2h -v
GOSTRIP_STD_SWEEP=1 GOSTRIP_STD_SWEEP_FLAGS="-reflect -template -runtime -fips-inits" \
  GOSTRIP_STD_SWEEP_OUT=test/stdsweep/report-fips-inits go test ./test/stdsweep -timeout 2h -v
```

結果（go1.27.1 linux/amd64、全文は `test/stdsweep/report*/stdsweep.md`）。空のプログラムは 1,895,863 バイトで、同じフラグで
go-strip にかけると 1,730,845 バイトです（`-runtime` の分）。*増分* は元の空プログラムとの差、*残り* は go-strip 済みの空プログラムとの差で、
import 自体のコストだけを比べています。

| | 計測 | 動作同一 | import による増分の合計 | 抑制率 |
|---|---:|---:|---:|---:|
| `-reflect -template -runtime` | 179 | 179 | 99.5MB → 32.8MB | **67.0%** |
| `-reflect -template -runtime -fips-inits` | 179 | 179 | 99.5MB → 24.0MB | **75.8%** |

増分が 100KB を超える 116 パッケージの抑制率は、中央値で 79.2% です。`time/tzdata` は、blank import だけだと
リンクエラーになる（Go 側の制約）ため計測から外しています。主なものは次のとおりです。

| package | 元 | `-reflect -template -runtime` | `-fips-inits` も |
|---|---:|---:|---:|
| net/http | 5.36MB | 2.73MB（増分 71.2% 抑制） | 2.15MB（87.9%） |
| expvar | 6.98MB | 2.73MB（増分 80.4% 抑制） | 2.15MB（91.7%） |
| net/http/pprof | 6.95MB | 2.73MB（増分 80.3% 抑制） | 2.15MB（91.7%） |
| net/rpc | 6.54MB | 3.55MB（増分 60.8% 抑制） | 2.98MB（73.1%） |
| crypto/tls | 4.11MB | 2.72MB（増分 55.4% 抑制） | 2.30MB（74.4%） |
| html/template | 3.42MB | 1.76MB（増分 97.9% 抑制） | 1.76MB（97.9%） |
| go/types | 3.05MB | 2.72MB（増分 14.2% 抑制） | 2.72MB（14.2%） |

net/http で残る約 0.41MB（`-fips-inits` 時）のうち、cgo（`net` の名前解決）の分は小さく、`CGO_ENABLED=0` にしても縮小後で
24KB しか変わりません（2,308,805 → 2,284,780）。
go/types と go/importer は、`Universe` を作る `func init` が残ることが主因で、今後の課題です。

この網羅テストを作る過程で、次の問題を見つけて直しました。

* **グラフに現れない変数**: `var DefaultTransport = &Transport{...}` のように、コンパイラが静的データと「init でフィールドを
  書き込むコード」に分けて生成する変数は、変数自体がどこからも参照されないのでグラフに現れません。それでも初期化コードと
  静的データから辿れるもの（Proxy 関数など）は残っていました。グラフに無いパッケージ変数も未使用として扱うようにしたところ、
  net/http の blank import が 5.36MB → 2.95MB になりました。
* **FIPS モジュールのシンボル種別**: Go 1.24 以降、`crypto/internal/fips140/...` は `STEXTFIPS`/`SNOPTRDATAFIPS` という
  別の種別です。これを init 関数・変数として認識しておらず、FIPS の init が起点扱いになって、そこから辿れるものが誤って
  生きていると判定されていました。なお FIPS モジュール自身の初期化子（自己テスト CAST の登録）は既定では書き換えず、
  `-fips-inits` で明示的に許可します。`GODEBUG=fips140=on` で動かす場合、削除した自己テストは走りません。
* **非公開型の推論**: `var le = binary.LittleEndian` のように、別パッケージの非公開型を推論している変数は、型名を書けない
  ので書き換えられませんでした。型の宣言ファイルに `type Gostrip_littleEndian = littleEndian` を足すようにしました。
  書き換えられない候補は差し戻し扱いにします（以前は毎ラウンド再提案されていました）。
* **知識の追加**:
  * タイムゾーンの遅延読み込み（`time.Date` などから `/etc/localtime` を読む）は観測できない
  * fmt の `%w`/`%v` で interface 経由に呼ばれる `Error`/`String` は、慣習として副作用を持たない
  * クロージャが捕捉した関数値の呼び出しは、クロージャを作る側で解決する（`http.HandleFunc` → `ServeMux.register`
    の内部がこれで解析できるようになり、expvar は 6.98MB → 2.88MB）
* **悪化させない**: 削るものがほとんど無いパッケージ（container/heap など）では、配置揃えで数十バイト大きくなることが
  ありました。結果が元より大きい場合は、元のバイナリをそのまま出力します。

## runtime の削減（`-runtime`）

空のプログラム（`func main() { print("hello") }`）でも 1.90MB あり、その大半が runtime です（コード 430KB、データ 474KB、
関数表 `.gopclntab` 538KB の多く）。runtime の機能ごとに「そこからしか到達しないバイト数」を測ると、使わなければ
要らないはずのものが残っていました。

| 機能 | そこからしか到達しない量（シンボル） | 有効にする手段 |
|---|---:|---|
| 実行トレーサ | 53.6KB | `runtime/trace`（`runtime.StartTrace`） |
| CPU プロファイラ | 12.9KB | `runtime/pprof`（`runtime.setcpuprofilerate`） |
| cgroup 対応 | 12.2KB | 常に動く（コンテナの CPU 制限から GOMAXPROCS を決める） |
| GODEBUG の解析 | 4.8KB | 常に動く |
| デバッガからの関数呼び出し | 4.6KB | delve の `call` |

トレーサと CPU プロファイラは、有効化する関数を誰も呼ばなければ絶対に動きません。それでも残るのは、スケジューラや
シグナルハンドラに `if traceEnabled() { ... }` のようなフックが静的に入っているからです。`-runtime` は、最終バイナリの
グラフで有効化関数（`runtime.StartTrace`、`runtime.setcpuprofilerate`）が存在しないことを確かめたうえで、フックの条件を
overlay で定数 false にします（`trace.enabled` を読む関数を `false && trace.enabled` に、`sigprof` 冒頭の `prof.hz == 0`
判定を `true || ...` に）。これでコンパイラがフックを消し、リンカがサブシステムごと落とします。動作が変わるのは
「到達できないコード」だけです。

| | 元 | `-runtime` |
|---|---:|---:|
| 空のプログラム | 1,895,823 | **1,730,805（-8.7%）** |
| 空のプログラム（`-ldflags="-s -w"`） | 1,220,768 | **1,114,272（-8.7%）** |
| `_ "net/http"`（`-runtime -fips-inits`、`-s -w`） | 3,600,647 | **1,392,903（-61.3%）** |
| `runtime/trace` を使うプログラム | 2,422,031 | 2,307,869（トレーサは残し、CPU プロファイラだけ削除。トレースも正常に取れる） |

テストバイナリには適用しません（`go test -trace` があるため）。cgroup 対応・GODEBUG・デバッガ呼び出しは、消すと
実行時の振る舞い（コンテナでの GOMAXPROCS、`GODEBUG` 設定、delve の `call`）が変わり、得られるのも合わせて 20KB 程度
なので、実装していません。

環境変数について: プログラムが環境変数を読まなければ、`syscall.envs`（runtime から受け取る写し）、`syscall.copyenv`、
`os.Args` の初期化は、通常の初期化子削除で既に消えます（hello の縮小版から無くなっていることを確認済み）。残るのは
runtime 自身の `runtime.envs`（起動時に全環境変数を文字列にコピーする）で、runtime が `GODEBUG`、`GOGC`、`GOMAXPROCS`、
`GOMEMLIMIT`、`GOTRACEBACK` を読むために必要です。必要な時だけ生の envp を走査する形にもできますが、サイズは変わらず、
起動時の数 KB のコピーが減るだけなので、手を入れていません。

ほかに測ったもの: `-ldflags="-s -w"`（DWARF とシンボル表）は空のプログラムで 675KB（35%）減り、go-strip と併用できます。
`-trimpath` は 4KB しか変わりません。

## テストと実行時観測による検証（`go-strip test`）

静的解析と知識ベースの判断を、プログラム自身のテストと実行時の観測で確かめます。

```
go-strip plan -reflect ./cmd/app                       # 判断をプランに書き出す
go-strip test -main ./cmd/app -plan go-strip.yaml ./... # 検証して、結果をプランに書き戻す
```

1. **本番の削除をテストバイナリに適用して、テストを走らせる**: `-main` のプログラムについて決めた削除を、各パッケージの
   テストバイナリ（`go test -c`）に適用します。テストバイナリは本番と到達範囲が違う（テストコードが本番では未使用の
   変数を読む）ので、テストバイナリにも同じリンカ事後検証をかけ、そこで参照が残る削除だけをそのテストバイナリから外します。
   元のテストバイナリと縮小版の両方を実行し、元では通るのに縮小版で落ちるテストを回帰として報告します。
   text/template の特殊化と許可リストは本番専用なので、テストバイナリには適用しません。
2. **リフレクションの計測**: 縮小版のテストバイナリには reflect の計測を入れ、`Method`/`MethodByName` で実際に引かれた型を
   集めます。本番の許可リストに無い型は `reflect_extra_types` に追記します。
3. **起動時の比較**（linux、strace があれば）: 元版と縮小版の本番プログラムに、init 完了を知らせる印を runtime に入れて
   起動し（`GOSTRIP_INIT_MARK=1` のときだけ stderr に出る）、main に入るまでのシステムコールを比べます。メモリ管理や
   スケジューリング由来のもの（mmap、futex、`prctl(PR_SET_VMA)` など）は除き、`write`、`prlimit64 ... set`、`socket` などの
   状態を変える呼び出しの差を強調します。
4. **panic 警告の検証**: 環境（環境変数、引数、ファイル、時刻、乱数）を見ない決定的な初期化子の「may panic」警告は、
   元のプログラムが init を完走すれば当たりません。プランの該当項目に `verified:` を付けます。

`testdata/apptests` での結果:

* テスト回帰なし。テストバイナリには本番の削除 858 件を適用し、テストコードが使う 661 件はそのバイナリだけで除外。
* テストだけで RPC 登録している `calc.Echo` が本番の許可リストに無いことを検出し、プランに追記。
* init 中のシステムコールの差は `fcntl F_GETFL`（元 3 回、縮小版 2 回）だけ。使われない `os.Stdin` の `NewFile` を
  消したためで、読み取りだけの呼び出し。
* 10 件の panic 警告を検証済みにした。

go-strip 自身に対しても実行し、11 パッケージのテストがすべて通り、起動時のシステムコールにも差がないことを確認しました。

この仕組みで実際に見つけて直した問題が 1 つあります。gob は `var tReserved1 = bootstrapType(...)` の中で通し番号
（`nextId`）を進めます。本番では gob ごと未使用なので、どちらも消せます。ところがテストバイナリでは `nextId` は使われ、
`tReserved1` 自体は誰も参照しません。事後検証は「初期化子が名前を付けている変数」しか見ていなかったので、これをすり抜けて
gob の init が panic しました。いまは、初期化子が**書き込むすべての未使用変数**（他パッケージのカウンタや登録先を含む）が
バイナリから消えたかを確かめます。本番の事後検証も同じく強くなっています。

注意点:

* テストで確かめられるのは、テストが通る経路だけです。テストは削除の根拠にはせず、判断の検証にだけ使います。
* Go は module cache（`GOMODCACHE`）にあるファイルの overlay を禁止しているので、サードパーティの依存パッケージは
  書き換えられません（初期化子の削除対象外）。`go mod vendor` した依存は書き換えられます。

## 仕組み

```
             ┌──────────────── 1. 解析用リンク ────────────────┐
go build ──▶ │ -toolexec で cmd/link をパッチ版に差し替え         │──▶ 完全な到達グラフ
             └──────────────────────────────────────────────────┘    (シンボル, サイズ, 全リロケーション, ルート)
                                   │
   2. live = ルートから「init 関数を経由せずに」到達できるもの
      dead var = 到達はしているが live でないパッケージ変数（init からしか触られていない）
                                   │
   3. 初期化単位ごと（var の初期化式 1 つ / func init 1 つ）に SSA 上で副作用解析
      ・書き込むグローバルがすべて dead var（または無害と分かっているもの）
      ・システムコール、goroutine、チャネル、解決できない動的呼び出しがない
      ・書き込む変数を、残す側の初期化コードが読んでいない（不動点で反復）
                                   │
   4. -overlay でソースを書き換え: `var X = expr` → `var X T`、`func init(){...}` → 空
                                   │
   5. 再リンクして事後検証（健全性の要）:
      初期化子を消した変数がまだバイナリに残っていれば = 誰かが参照している → 差し戻し
                                   │
   6. 新たに dead になったものがあれば 1 に戻る。最後に標準ツールチェーンで最終ビルド
```

### なぜパッチ版リンカなのか

既存の `-ldflags=-dumpdep` は「最初に見つかった親」しか出さない全域木なので、
「init 経由でしか到達しない」は判定できません。`cmd/link/internal/ld/deadcode.go` の 2 か所に
フックを入れ、デッドコード除去後に全エッジを書き出すようにしました（`internal/toolchain`）。
GOROOT のソースから `go build -overlay` でビルドするため、ツールチェーンと必ず一致し、
出力形式（ELF/PE/Mach-O/wasm）に依存しません。最終成果物は**標準のリンカ**で作ります。

なお Go コンパイラ自身も、副作用のない大きな map の初期化に限って同じことをしています
（`map.init.N` への弱い参照。`cmd/compile/internal/staticinit`）。go-strip はこれを
任意の型・関数呼び出しを含む初期化式と `func init` に一般化したもの、と言えます。

### 決定論的な部分と「知識」の部分

ご指摘のとおり、決定論的なロジックだけでは足りません。役割を次のように分けています。

* **決定論**（`internal/purity/effects.go`）: SSA 上のフロー非依存・フィールド非依存の points-to 風
  効果解析です。関数ごとに「書き込む / 読むグローバル」「書き込む引数」「呼び出す関数値引数」を要約し、
  クロージャや `sync.Once.Do(f)` の f のような高階呼び出し、interface 呼び出し（実行時型に限った CHA）も扱います。
* **知識ベース**（`internal/purity/knowledge.go`）:
  * 無害なグローバル: `sync` のプール、`fmt.ppFree`、reflect / godebug / unique のキャッシュ、runtime の内部状態
  * 本体を解析しない関数: runtime、atomic、reflect、Mutex など
  * システムコールの入口（`syscall.Syscall*`、`RawSyscall*`、`x/sys`、`syscall/js`、wasip1 の import）は
    観測可能な効果として扱う。ただし読むだけのもの（`Fstat`、`Getrlimit` など）は許可する
  * `os.NewFile` は「既存の fd を包むだけで、*File を使わなければ観測できない」
  * `sync.runtime_registerPoolCleanup` は GC フックの登録なので残す
  * **fmt のモデル**: `Sprintf`/`Errorf` 系は、呼び出し箇所で可変長引数の中身を SSA から復元し、
    実際に呼ばれうる `String`/`Error`/`Format` メソッドだけを解析する（fmt 本体は interface 呼び出しの塊なので、そのままでは解析できない）
  * **遅延初期化**: グローバルな `sync.Once` での `once.Do(f)` が f の中で行うパッケージ状態への書き込みは、
    キャッシュとして無害とみなす（必要になった人が同じ Once を通して作り直す）。I/O などは従来どおり不可
  * panic でしか終わらない基本ブロックの効果は無視する（正常完了後に観測されないため）。代わりに、
    検証目的の panic には警告を付けてユーザーに判断を委ねる
* **事後検証**（`analyze.go`）: 削除を予測する解析が見落としても、リンカが「参照が残っている」と言えば差し戻します。
  関数値として登録されたデコーダ（`image.RegisterFormat`）、interface 経由のメソッド、不透明な関数の中の読み取りなどを
  実際にここで捕まえています（imagedemo で 16 件、httpjson と cli で各 1 件）。

判定理由は `go-strip analyze -v` か `-json report.json` で全件見られます。例:

```
false syscall: func init #0 (rlimit.go) effects not analyzable: ... system call syscall.RawSyscall6
false sync: func init #0 (pool.go) effects not analyzable: calls sync.runtime_registerPoolCleanup: registers GC hook
false crypto/x509: var oidSignature... is read by kept initializer (crypto/x509: var signatureAlgorithmDetails)
revert image/gif: var errTooMuch: image/gif.errTooMuch still referenced by image/gif.(*blockReader).close
```

## fmt の特殊化と Unicode DB について

「`fmt.Println` の引数が英数字だけなら Unicode DB を引き込まないようにしたい」というご要望について、まず実測しました。

* hello world に入っている unicode / strconv の表は合計 **約 4KB** しかありません。中身は fmt の `%U`/`%q` 経路
  （`fmt.(*fmt).fmtUnicode` → `strconv.IsPrint`）と、runtime の panic で浮動小数を表示する経路（`pow10Tab`）です。
  大きな Unicode 表（`unicode.Categories` など）は、`unicode.IsUpper` / `strings.ToUpper` / `regexp` を使ったときに初めて入ります。
* 本当に重いのは **fmt + reflect + internal/fmtsort そのもので、約 291KB（hello の 12.4%）** でした
  （`go-strip diff` で、fmt を使わない同等のプログラムと比べた値）。

fmt の printer は全 verb を 1 つの関数群で処理するので、リンカは `%U` の経路だけを捨てることができません。
そこで fmt の特殊化は、メインモジュールの呼び出しのうち次の条件を満たすものを、
`strconv.Append*` を直接使うコードに書き換えます（`internal/fmtspec`）。

* 書式が定数で、verb が `%v %s %d %t %q %%` だけ（フラグ・幅・精度なし）
* 引数が `String`/`Error`/`Format`/`GoString` メソッドを持たない基本型（名前付きの型も可）
* `Print`/`Println`/`Printf`/`Fprint*` は戻り値を使っていない文に限る。`Sprint*` と `Errorf`（`%w` なし）は式の中でも可

対象は `Println`/`Print`/`Printf`/`Sprint*`/`Fprint*`/`Errorf` です。区切りの空白や `float32` の表示も fmt と同じ規則で再現していて、
NaN/±Inf/-0/最大値・最小値を含む `testdata/fmtcases` で 1 バイトも違わないことを確認しています。
プログラム全体で fmt が不要になれば（hello なら）、fmt・reflect・Unicode 表がまとめて消えて **-13.6%** になります。
一方で、標準ライブラリ自体が fmt を使っている場合（net/http など）は効果が小さく、cli ではかえって数 KB 増えました（-5.55% → -5.50%）。
そのため既定では、fmt が丸ごと消える見込みのときだけ適用します（cli では自動で見送り、理由を表示します）。`-fmt` で常に適用できます。

**Unicode DB を外部ファイルにしてプログラム間で共有する案**について: Go の表は `*RangeTable`（スライスを含むポインタ構造）として
静的に初期化されているので、そのまま共有ライブラリには出せません。現実的な道筋は、

1. overlay で `unicode` の表を「初回アクセス時に mmap したファイルから復元する」実装に差し替える
   （`unicode.Is(tbl, r)` の呼び出し側は変えずに、表を遅延ロードされるポインタにする）
2. 表の直列化形式（ソート済みの範囲配列）を定義し、`/usr/share/go-unicode/<version>.bin` のように配置する

の組み合わせです。go-strip の overlay の仕組みで実装できますが、今回は測定と設計だけで止めています。
（`-linkshared` は現行の Go では事実上使えません。）

## text/template の特殊化（`-template`）と「MB 単位で太る」問題

fmt を少しリンクしただけで MB 単位で太るように見える原因を測ったところ、fmt の switch に残る未使用機能は
数十 KB しかありませんでした（hello で `printValue` 23KB、`%q`/`%U` 9.5KB など）。MB 単位の主因は
**`reflect.Value.MethodByName(非定数)`** でした。これが 1 か所でも到達可能だと、リンカは
「interface に入りうる全型の exported メソッド」を全部残します。text/template の `evalField` がこれに当たり、
cli では 898KB（18%）がこのせいでした。

コンパイラは `MethodByName("定数")` には `R_USENAMEDMETHOD`（その名前のメソッドだけ残す）を出します。
そこで `-template` は、プログラム中で到達可能なテンプレート生成をすべて調べ、名前を集めます。

* `Parse(定数)`、`Parse(//go:embed の string/[]byte)`、`ParseFS(embed.FS, 定数パターン)`、`Delims(定数, 定数)` は解析できる
* `ParseFiles`、`ParseGlob`、`AddParseTree`、実行時文字列の `Parse`、`Parse` のメソッド値などが 1 つでもあれば、
  理由を出して適用しない（`tmpldyn` がその例）

解析できた場合は、`text/template/parse` でフィールド・メソッド位置の識別子を集め、`exec.go` の
`ptr.MethodByName(fieldName)` を、それらの名前だけの `switch` に overlay で差し替えます（html/template も
実行は text/template なので同じ）。テンプレートに現れない名前は「メソッドなし」になりますが、
テンプレートに現れない名前で `evalField` が呼ばれることはないので、挙動は変わりません。

ビルドの最後には、非定数の Method/MethodByName を呼ぶ関数がまだ残っていれば `note:` として表示します
（他のライブラリが原因で効果が出ないときの手がかりになります）。

## リフレクションの全メソッド保持（`-reflect`）

非定数の `reflect.Value.Method(i)`/`MethodByName(name)`/`reflect.Type.Method(i)` が 1 か所でも到達可能だと、
リンカは「interface に入りうる全型の exported メソッド」を残します。text/template は `-template` で原因そのものを
消せますが、net/rpc（`rpc.Register` は受け取った型のメソッドを `Type.Method(i)` で列挙する）や、同種の外部ライブラリは
名前が静的に分かりません。`-reflect` は代わりに「そこに届きうる型」を求め、リンカがその型のメソッドだけを残すようにします。

1. **起点の特定**: パッチ版リンカが、全保持でしか残らなかったメソッドに印を付けて書き出す。それを除いて到達できる
   起点だけを「根本原因」として扱う（`reflect.Value.Method` 自身や json/v2 の昇格ラッパーなどは巻き添えとして除外）。
2. **前向きの型の流れ**（`internal/reflflow`）: SSA 全体で、interface・`reflect.Value`・`reflect.Type` に入りうる
   具体型を伝播する VTA 風の解析。フィールド単位・要素型単位・グローバル・ローカルセルでメモリを区別し、
   アドレスが漏れたセルだけを型単位のセルにつなぐ。interface 呼び出しは受け手に届いた型からその場で解決し、
   戻り値はタプル要素ごとに区別する。reflect 自体は解析せずモデル化する（`TypeOf`/`ValueOf` は型を素通し、
   `Elem`/`Field`/`New` などは構造的な閉包、`Set` 系は受け手の型のセルへ書き込み）。
   対象はリンク後のバイナリに残る関数と、そこから静的に呼ばれる（インライン化された）関数。
3. **後ろ向きの出どころ検索**: 起点の受け手から定義を遡り、`reflect.TypeOf(x)`/`ValueOf(x)` を経て
   `MakeInterface(x)`（x の静的型が確定する点）まで辿る。`PointerTo`/`Elem`/`Indirect`、引数・戻り値・フィールドへの
   書き込み元も辿る。辿れない所（コード上でアドレスが漏れたセルなど）では 2 の結果に戻し、「不正確」と明示する。
   net/rpc の例では、前向きだけだと 2,096 型（汚染されている）なのが、後ろ向きで正確に 6 型
   （`main.Arith`、`main.Echo` とそのポインタ）になる。
4. **リンク**: 最終リンクにパッチ版リンカを使い、全保持の対象を許可リストの型に限定する。許可されない型も
   メソッドの**型記述子**だけは残すので、リフレクションから見て壊れた型にはならない。

安全網:

* 許可リストの漏れで消えたメソッドが呼ばれると、ランタイムは次のメッセージで止まる
  （`runtime.unreachableMethod` の文言を overlay で差し替え）:
  `unreachable method called: the method was probably dropped by go-strip's reflection allowlist; add its receiver type to reflect_extra_types ...`
* `go-strip reflect-trace ./cmd/app -- 引数` は、reflect の `Method`/`MethodByName` に計測を入れたバイナリを作って実行し、
  実際に引かれた型を記録する。プランの静的結果にない型は `reflect_extra_types` に追記される。
  rpcmiss（`reflect.Value.Set` で登録する例）で、静的に漏れた `*main.Hidden` をこれで補えることを確認済み
  （現在は `Set` もモデル化したので、静的解析だけでも拾える）。
* プランには根本原因ごとの型の一覧、正確かどうか、前向き解析の上限が `reflect_triggers` として出る。

既知の限界: 後ろ向き検索は、コード上でアドレスが取られていないセルへのリフレクションや unsafe 経由の書き込みを
考慮しない（そのため上の安全網を用意している）。`reflect.Type.Methods()` などのイテレータは、呼び出し箇所の受け手に
帰属させる。

## プランファイル（オプトアウト）

全自動に任せたくない場合のために、削除候補をすべて YAML に書き出し、項目ごとに止められるようにしました。

```yaml
# (testdata/tmpl で linux/amd64 と js/wasm の 2 回実行した結果から抜粋)
fmt: false
template: true
initializers:
  - id: 'main: var unusedRE'
    action: remove            # 既定は remove。keep にすると残す
    file: main.go:68
    warnings:
      - 'may panic: calls regexp.MustCompile'
    targets: [js/wasm, linux/amd64]
  - id: 'os: var Stdin'
    action: remove
    file: $GOROOT/src/os/file.go:72
    targets: [js/wasm, linux/amd64]
not_removable:                # 毎回再生成。残した理由の説明
  - id: 'encoding/base32: var HexEncoding'
    reason: 'encoding/base32.HexEncoding is read by kept initializer (encoding/json/v2: var encodedLenBase32Hex)'
```

* `go-strip plan` で書き出し、`go-strip build -plan go-strip.yaml` でそれに従います。新しく見つかった候補は
  `remove` で追記し、ユーザーが書いた `keep` は保持します。id で突き合わせるので、複数ターゲットで共用できます。
* `fmt:` / `template:` もプランに保存されます。コマンドラインで明示した `-fmt` / `-template` はプランより優先されます。
* 自分のコードでは、宣言の上に `//go-strip:keep` と書けばオプトアウトできます（公式ならビルドコメントで行う部分に相当）。
* `warnings` は「起動時の検証をしている」初期化子に付きます。初期化子の中で直接 `panic` しているものと、
  `Must*` 系（`template.Must`、`regexp.MustCompile` など）を呼ぶものです。消すと、不正な定数でも
  panic しなくなります。ライブラリ奥深くの偶発的な panic（負の長さなど）は対象外です。
* 残した側の判断も含めて、すべての決定は `not_removable` に理由付きで残ります。
* `-reflect` を使うと `reflect: true`、`reflect_extra_types`（手で追加する型）、`reflect_triggers`（毎回再生成）が加わります。
* `go-strip plan -template` は、テンプレート特殊化で残す名前ごとの追加コストを、名前を 1 つずつ外して
  リンクし直した差で測り、`template_name_costs` に書きます（数百バイトのぶれはリンク時の配置揃えによるもの）。

## バイナリ単体で何ができるか（`inspect` / `patch`）

ソースがなくても、次のことはできます（`internal/binfmt`）。

* ELF / PE / Mach-O: シンボル（サイズのない形式は次のシンボルまでの距離で補う）、`go:main.inittasks` と
  `go:runtime.inittasks` から **init の実行順と関数** をデコード（PIE は `R_*_RELATIVE` を解釈）
* 参照グラフの復元: amd64 は x86asm による RIP 相対参照と call、arm64 は ADRP+ADD/LDR/STR、ADR、BL/B、リテラルロード、
  データ領域はポインタのスキャン。そこから「init 関数を通らないと到達しないバイト数」を init 関数ごとに推定します
* wasm: name セクションから関数名、code セクションから関数サイズ、命令列をデコードして `call` グラフを作り、同じ推定をします
  （wasm のデータにはシンボルがないので、データは合計のみ）
* `patch`: 指定した init 関数の inittask スロットを、既存の空関数（`runtime.mapinitnoop` など）に向け直します。
  他の init の順序とリロケーション（PE のベースリロケーション、ELF PIE の RELA、Mach-O の rebase）はそのまま保たれます。
  ELF・PIE で実行して確認済み。chained fixups を使う Mach-O と wasm は未対応です

ただし、**ファイルを小さくするのはバイナリ単体では無理**です。リロケーション情報なしではコードやデータを詰め直せません。
`patch` で減るのは起動時の仕事とアロケーションだけです。また、型記述子のメソッドテーブルのような 32bit オフセットの参照は
復元していないので、`inspect` の推定は診断用です（判定には使っていません）。サイズを減らすには `go-strip build` を使います。
`.s` 出力は使っていません。コンパイラのオブジェクトをリンカが読んだ後のグラフのほうが、正確で手間も少ないためです。
実行時プロファイルとしては `GODEBUG=inittrace=1`（`go-strip inittrace`）で効果を確認しています。

## 安全性と限界

* 健全性の柱は 2 つです。**副作用解析**（消してよいか）と、**リンカによる事後検証**（消した変数が本当に未参照か）。
  後者は、リロケーションに現れる参照（関数値、interface、linkname、アセンブリ）をすべて含みます。
* 残るリスク:
  * 知識ベースの「不透明」「無害」という仮定が誤っている場合
  * panic する初期化子を消すと、panic しなくなる（壊れたプログラムが起動するようになるだけですが、振る舞いは変わります）
  * unsafe でアドレスを計算して読むコード
* 次のものには触りません: runtime、`internal/runtime/*`、cgo で処理されたファイル、FIPS 140 モジュール（`-fips-inits` で許可）、
  module cache にある依存パッケージ（Go が overlay を許さないため。vendor すれば対象になる）。
  `-exclude` で除外を追加できます。
* 最終成果物は通常は標準のツールチェーンで作りますが、`-reflect`（または `-reflect-allow`）のときだけ最終リンクに
  パッチ版リンカを使います（GOROOT のソースから作る、許可リストの判定が 1 か所増えただけのもの）。
* 生成した overlay は `-work` ディレクトリに残ります（`overlay.json` と書き換え後のソース）。差分をレビューできます。

## レイアウト

```
cmd/go-strip          CLI（toolexec のシムを兼ねる）
internal/toolchain    パッチ版リンカのビルドと go build の実行
internal/graph        到達グラフ、live / dead var の判定
internal/purity       SSA 効果解析と標準ライブラリの知識ベース
internal/analyze      反復・書き換え・事後検証のパイプライン
internal/fmtspec      fmt 呼び出しの特殊化
internal/tmplspec     text/template の MethodByName 特殊化
internal/reflflow     リフレクションの受け手の型の解析（前向きの型の流れ＋後ろ向きの出どころ検索）
internal/reflecttrace reflect の計測と、実行時エラーメッセージの差し替え
internal/startup      init 完了の印と、起動時システムコールの記録・比較（strace）
internal/rtprune      runtime の削減（有効化できない機能のフックを定数化）
internal/testrun      go-strip test（テストバイナリでの検証）
testdata/apptests     go-strip test の検証用（テスト付きの小さなアプリ）
internal/plan         プランファイル（YAML）の読み書き
internal/binfmt       ELF/PE/Mach-O/wasm の読み込み、inittask、逆アセンブル、パッチ
internal/inittrace    GODEBUG=inittrace=1 の集計
testdata/             検証用プログラム
test/stdsweep/        標準ライブラリ blank import の網羅テストとレポート
scripts/verify.sh     linux で元バイナリと出力を比較
scripts/cross.sh      各ターゲットのサイズ比較と wasm 実行（Node.js）
```
