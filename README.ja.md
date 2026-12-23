# go-treeshake

**Go のパッケージ初期化を tree shaking します。`go build` の代わりに `go-treeshake build` を使うと、バイナリが小さくなります。**

[English](README.md)

Go では、パッケージを import しただけで、そのパッケージの初期化が走ります。パッケージ変数が計算され、`init()` が実行され、
それらが触るものはすべてバイナリにリンクされます。空のプログラムに `import _ "net/http"` を 1 行足すだけで、
1.2MB が 3.6MB になります（`-ldflags="-s -w"`）。

go-treeshake は、プログラムが結果を使わない初期化を見つけ、消しても観測できる違いが出ないことを確かめてから取り除きます。
そのうえで、その初期化だけが必要としていたコードとデータをリンカに捨てさせます。ほかにも、標準のリンカが安全側に倒して
残しているものをいくつか取り除きます（[何を削るか](#何を削るか)）。

```
$ go build           -ldflags="-s -w" -o app .   # 3,612,935 バイト（import _ "net/http"、Go 1.27.5）
$ go-treeshake build -ldflags="-s -w" -o app .   # 1,810,695 バイト（-49.9%）
```

| プログラム（linux/amd64、`-ldflags="-s -w"`） | `go build`（Go 1.27.5） | `go-treeshake build`（Go 1.27.5） | Go 1.28rc1 |
|---|---:|---:|---:|
| hello world（`fmt.Println`） | 1.52MB | 1.18MB（-21.9%） | -18.1% |
| flag・regexp・text/template を使う CLI | 3.29MB | 2.43MB（-25.9%） | -26.7% |
| `import _ "net/http"` + `print("hello")` | 3.61MB | 1.81MB（-49.9%） | -47.8% |
| net/rpc のサーバとクライアント | 6.07MB | 3.11MB（-48.8%） | -48.3% |
| JSON を返す HTTP サーバとクライアント（net/http の大半を使う） | 7.21MB | 7.01MB（-2.8%） | -2.7% |

上の表のバイナリは、すべて元と同じ動作をします。例外は 1 つだけで、同じ内容の関数を 1 つにまとめた場合（同一コードの畳み込み。
既定で有効）、まとめられた関数はスタックトレースや `runtime.Caller`/`FuncForPC` で残した関数の名前と行番号を示します。
`-no-icf` で無効にできます。ELF（Linux）、PE（Windows）、Mach-O（macOS）、WebAssembly
（`js/wasm`、`wasip1/wasm`）に対応しています。Go 1.27.5 と Go 1.28rc1 で検証しています。検証の方法と結果（標準ライブラリの
全パッケージを使った網羅テストを含む）は [docs/verification.ja.md](docs/verification.ja.md) にまとめています。

## インストール

```
go install github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest
```

モジュールでバージョンを固定する場合（Go 1.24 以降の tool 依存）:

```
go get -tool github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest
go tool go-treeshake build -o app ./cmd/app
```

必要なもの: ソースツリー付きの Go ツールチェーン（`$(go env GOROOT)/src`。公式配布物と `actions/setup-go` には含まれています）。
Go 1.27.5 と Go 1.28rc1 で検証しています。go-treeshake は標準ライブラリを自分の `go/parser`・`go/types` で解析するので、
ビルドに使う Go と同じかそれより新しい Go でビルドされている必要があります。古い場合は理由を示して止まります
（そのツールチェーンで `go install` するか、`go tool` を使えば自動的に満たされます）。初回の実行時に、GOROOT のソースからパッチを当てたリンカをユーザーキャッシュ
（Linux では `~/.cache/go-treeshake`）に作ります。数秒かかるのは初回だけです。

### Docker のビルドで使う

リリースごとに、バイナリだけを入れたイメージ（静的リンク、linux/amd64 と linux/arm64）を `ghcr.io/shibukawa/go-treeshake` で
公開しています。マルチステージの Dockerfile のビルドステージにコピーして使います。

```dockerfile
FROM golang:1.27 AS build
COPY --from=ghcr.io/shibukawa/go-treeshake:v0.1.2 /go-treeshake /usr/local/bin/go-treeshake
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# キャッシュのマウントで、go build のキャッシュと go-treeshake のパッチ版リンカをビルド間で再利用する
RUN --mount=type=cache,target=/root/.cache \
    CGO_ENABLED=0 go-treeshake build -ldflags="-s -w" -trimpath -o /out/app ./cmd/app

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]
```

タグ: リリースごとに `vX.Y.Z`（と `X.Y.Z`、`X.Y`）、最新のリリースに `latest`。イメージは Go 1.27 でビルドしているので、Go 1.27 以前の
ビルドステージで使えます。より新しい Go では、それでビルドしたイメージが公開されるまで、ビルドステージで `go install` を使ってください。

## 使い方

### `go build` の代わりに

```
go-treeshake build -o app ./cmd/app
go-treeshake build -o app -ldflags "-s -w" -trimpath -tags prod ./cmd/app
GOOS=windows GOARCH=amd64 go-treeshake build -o app.exe ./cmd/app
GOOS=wasip1 GOARCH=wasm go-treeshake build -o app.wasm ./cmd/app
```

`go build` のフラグ（`-ldflags`、`-tags`、`-trimpath`、`-gcflags` など）はそのまま渡り、`GOOS`、`GOARCH`、`CGO_ENABLED`、
`GOFLAGS` もいつもどおり環境変数から読みます。go-treeshake 自身が使う `-overlay` と `-toolexec` だけは指定できません。

実行すると、何をしたかを表示します。

```
removed 1353 initializers in 3 rounds
runtime: removed execution tracer, CPU profiler (cannot be enabled by this program)
reflection allowlist: not needed (no reflective method lookup reachable)
size: 5361966 -> 2727702 bytes (-2634264, -49.13%)
```

結果が元より大きくなる場合（ごく小さなプログラムで数バイト大きくなることがあります）は、元のビルドをそのまま出力します。

### オプション

`-fips-inits` 以外はすべて既定で有効です。個別に止めるには `-no-<名前>`（`--no-fmt` でも可）を付けるか、プランファイルで
指定します。優先順位は「コマンドラインで明示したフラグ > プランファイル > 既定値」です。

| オプション | 既定 | 内容 |
|---|---|---|
| （初期化子の削除） | 常に | 使われないパッケージ初期化を取り除く |
| `-no-fmt` / `-fmt` | 自動 | 自分のモジュールの単純な `fmt` 呼び出し（`fmt.Println("x", n)` など）を直接のコードに書き換える。既定では、それで `fmt` がバイナリから丸ごと消えるときだけ。`-fmt` で常に適用 |
| `-no-template` | 有効 | `text/template`・`html/template` のテンプレートがすべてビルド時に分かるとき、テンプレートから呼べるメソッドだけを残させる |
| `-no-reflect` | 有効 | `reflect` の `Method`/`MethodByName` が非定数の引数で呼ばれるとき、全型の exported メソッドではなく、その呼び出しに届きうる型のメソッドだけを残す |
| `-no-icf` | 有効 | 同一コードの畳み込み: コードとフレーム・GC のメタデータが同じ関数を 1 つだけ残す（amd64、arm64）。まとめられた関数は、スタックトレース、`runtime.Caller`、`runtime.FuncForPC` で残した関数の名前と行番号を示す |
| `-no-runtime` | 有効 | プログラムが有効にできない実行トレーサと CPU プロファイラを runtime から取り除く（`runtime/trace` や `runtime/pprof` を使わない場合） |
| `-no-deps` | 有効 | module cache にあるサードパーティのモジュールも書き換える。コピーからビルドし（`go.mod` は変更しない）、バイナリに入るファイル名とモジュール情報（`go version -m`、`runtime/debug.ReadBuildInfo`）は通常のビルドと同じになる |
| `-fips-inits` | 無効 | FIPS 140 暗号モジュール内の初期化（自己テストの登録）も取り除く。`GODEBUG=fips140=on` で実行しないプログラム向け。既定で FIPS モードになるビルド（`GOFIPS140`、`godebug fips140=on`）では使えない |
| `-plan ファイル` | | プランファイルに従い、更新する（後述） |
| `-v` | | すべての判断と理由を表示する |
| `-work ディレクトリ` | 一時ディレクトリ | 生成した overlay と途中のビルドを残す |
| `-exclude p1,p2` | | 指定したパッケージに手を触れない（末尾の `/` はその配下すべて） |

`go-treeshake analyze -v ./cmd/app` で、ビルドせずに判断だけを確認できます。

### 確認とオプトアウト: プランファイル

```
go-treeshake plan ./cmd/app                               # go-treeshake.yaml を書き出す
go-treeshake build -plan go-treeshake.yaml -o app ./cmd/app
```

`go-treeshake.yaml` には、go-treeshake が取り除く初期化子がすべて並び、残したものにはその理由が付きます。項目を止めるには
`action: keep` にします。新しく見つかった項目は `action: remove` で追加され、書き換えた選択は保持されます。ターゲットが
違っても同じファイルにまとめられます。起動時に何かを検証している初期化子（`regexp.MustCompile`、`template.Must`、
直接の `panic`）には `may panic` の警告が付きます。自分のコードでは、宣言の上に `//go-treeshake:keep` と書いても止められます。

```yaml
initializers:
  - id: 'main: var unusedRE'
    action: remove            # keep にすると残す
    file: main.go:68
    warnings:
      - 'may panic: calls regexp.MustCompile'
    verified: initialization completed in the original program; the initializer is deterministic
    targets: [linux/amd64]
```

プランファイルをリポジトリに入れておけば、変更を Pull Request でレビューできます。

### テストでの検証: `go-treeshake test`

```
go-treeshake test -main ./cmd/app -plan go-treeshake.yaml ./...
```

テストのある各パッケージについて、`./cmd/app` 向けに決めた削除を適用したテストバイナリを作り、元のテストバイナリと
並べて実行して、go-treeshake のときだけ落ちるテストを報告します。あわせて次のことを行い、回帰があれば非ゼロで終了します。

* テスト中にリフレクションで引かれた型を記録し、許可リストにない型をプランに追加する
* init 中のシステムコールを比較する（Linux、`strace` が必要）
* 決定的な初期化子の `may panic` 警告を検証済みにする

リフレクションの許可リスト付きでビルドしたプログラムが、消えたメソッドを呼ぶと
`unreachable method called: the method was probably dropped by go-treeshake's reflection allowlist ...` で止まります。
`go-treeshake reflect-trace -plan go-treeshake.yaml ./cmd/app -- <引数>` で実際に引かれる型を記録するか、`-no-reflect` でビルドしてください。

### そのほかのコマンド

```
go-treeshake inspect app          # init の順序、パッケージ別サイズ、init からしか届かない量の推定（ELF/PE/Mach-O/wasm）
go-treeshake diff app.orig app    # パッケージ別のサイズ差
go-treeshake inittrace ./app      # GODEBUG=inittrace=1 の集計（パッケージごとの時間と割り当て）
go-treeshake patch -disable unicode.init -o app2 app   # 既存のバイナリで特定の init 関数を飛ばす
```

### 何がバイトを残しているか: `go-treeshake bloat`

```
go-treeshake bloat ./cmd/app                       # go build で作られるプログラム
go-treeshake bloat -shaken ./cmd/app               # go-treeshake の結果（先に解析を実行）
go-treeshake bloat -why regexp/syntax ./cmd/app    # あるパッケージ（またはシンボル）がなぜ入っているか
go-treeshake build -graph app.graph -o app ./cmd/app && go-treeshake bloat -graph app.graph
```

`bloat` はリンカのシンボルグラフの支配木（dominator tree）を求め、シンボルとパッケージを **retained size**
（どこからも参照されなくなったときにバイナリから消える量。それを経由しないと届かないものを含む）の順に並べます。
`-why` は、プログラムのルートからの最短の参照の連鎖、どの連鎖も通るシンボル、参照元を表示します。
「リフレクションが任意の exported メソッドを呼びうる」ために残っている量も表示します。サイズはリンカのシンボル
サイズ（コード、データ、関数ごとの pc テーブルと funcdata）で、ヘッダ、シンボルテーブル、デバッグ情報、bss は含みません。

## GitHub Actions への組み込み

go-treeshake でリリース用バイナリを作る例です。

```yaml
name: release
on:
  push:
    tags: ['v*']
jobs:
  build:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        include:
          - { goos: linux,   goarch: amd64 }
          - { goos: darwin,  goarch: arm64 }
          - { goos: windows, goarch: amd64, ext: .exe }
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.27'
      - name: Cache go-treeshake's patched linker
        uses: actions/cache@v4
        with:
          path: ~/.cache/go-treeshake
          key: go-treeshake-${{ runner.os }}-${{ hashFiles('go.mod') }}
      - run: go install github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest
      - name: Build
        env:
          GOOS: ${{ matrix.goos }}
          GOARCH: ${{ matrix.goarch }}
          CGO_ENABLED: '0'
        run: >-
          go-treeshake build -plan go-treeshake.yaml
          -o dist/app-${{ matrix.goos }}-${{ matrix.goarch }}${{ matrix.ext }}
          -ldflags "-s -w" -trimpath ./cmd/app
      - uses: actions/upload-artifact@v4
        with:
          name: app-${{ matrix.goos }}-${{ matrix.goarch }}
          path: dist/
```

テストで削除を検証するジョブの例です（Linux ランナー。`strace` を入れると起動時の比較も行います）。

```yaml
  verify:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.27'
      - run: sudo apt-get update && sudo apt-get install -y strace
      - run: go install github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest
      - run: go-treeshake test -main ./cmd/app -plan go-treeshake.yaml ./...
```

補足:

* パッチ版リンカはランナーの GOROOT から作ります。キャッシュで省けるのはその数秒だけです。go-treeshake はキャッシュしたリンカを
  Go のバージョンとソースで識別するので、古いキャッシュが残っていても問題ありません。
* `-plan` を付けると、レビュー済みのプランファイルに従ってビルドします。ただし新しく見つかった削除候補は `action: remove` で
  追加されます。すべての変更をレビューしたい場合は、`git diff --exit-code go-treeshake.yaml` でジョブを失敗させてください。
* リリースビルドでは、go-treeshake のバージョンを固定してください（`@latest` ではなく `@vX.Y.Z`）。

## 何を削るか

* **使われないパッケージ初期化。** プログラムが結果を使わず、観測できる副作用もない変数の初期化式と `func init` の中身です。
  消した変数が最終バイナリでまだ参照されていれば、リンカを使った事後検証でその削除を差し戻します。
* **リフレクションによる全メソッド保持。** 非定数の名前で `reflect.Value.MethodByName(name)` を呼ぶ箇所が 1 つでもあると
  （`text/template`、`net/rpc` など）、リンカは interface に入りうる全型の exported メソッドを残します。go-treeshake は、実際に
  引かれうるものだけを残します。
* **到達できない runtime の機能。** 実行トレーサと CPU プロファイラは、有効にする手段がなくても、スケジューラやシグナル
  ハンドラのフック経由でリンクされたままになっています。
* **`fmt`**: 自分のモジュールでの使い方がすべて直接のコードに置き換えられ、ほかに必要とするものがない場合。
* **同じ内容の関数。** コンパイラは、`defer` ごとのラッパー、同じ形の型で実体化したジェネリック関数、生成されたマーシャリング
  コードなど、機械語がまったく同じ関数を多数出力します。リンカはそれらをすべて残しますが、go-treeshake は 1 つだけ残します
  （中規模以上のプログラムで 1〜3%）。

それぞれの判断の仕組みは [docs/design.ja.md](docs/design.ja.md) にまとめています。

## 制約

* ビルドには、小さなプログラムで数秒、50〜60MB のもので 1 分程度かかります（解析と再リンクを繰り返すため。
  [ビルド時間](docs/verification.ja.md#ビルド時間)）。普段の編集・ビルドではなく、配布用のビルドで使ってください。
* go コマンドは module cache 内のファイルの overlay を許さないため、書き換える可能性のあるサードパーティのパッケージは
  コピー（ユーザーキャッシュディレクトリの `go-treeshake/mods`）から、`replace` を足した別の `go.mod`（`-modfile`）でビルドし、
  ファイル名とモジュール情報を通常のビルドと同じものに戻します。`-no-deps`、ワークスペース（`go.work`）、自分で `-mod`/`-modfile`
  を指定した場合はこれを行いません。vendor したモジュールはそのまま書き換えます。
* runtime、`internal/runtime/*`、cgo で処理されたファイル、FIPS 140 モジュール（`-fips-inits` を付けない場合）には手を触れません。
* panic する初期化子（不正な定数に対する `regexp.MustCompile` など）を消すと、その panic も起きなくなります。そうした項目には
  プランファイルで `may panic` が付き、初期化子が決定的なら `go-treeshake test` で検証します。
* 同一コードの畳み込みは、まとめられた関数についてトレースバックの表示を変えます（名前と行番号が残した関数のものになる。呼び出しの
  連なりは変わらない）。また、それらの `reflect.Value.Pointer` が等しくなります。amd64 と arm64 の実行ファイル（内部リンク・外部リンクとも）でだけ行い
  （wasm、共有ライブラリ、プラグインでは行わない）、runtime と FIPS 140 モジュールの関数はまとめません。`-no-icf` で無効にできます。
* リフレクションの許可リストは、静的解析と実行時の安全網を組み合わせたものです。詳しくは
  [docs/design.ja.md](docs/design.ja.md#リフレクションの全メソッド保持-reflect) を参照してください。
* 実行時の動作は Linux（ELF）、WebAssembly（Node.js）、CI（`.github/workflows/verify.yml`）で Windows（PE）と macOS（Mach-O）で
  確認しています。
* リフレクションの型フロー解析は、多くのプログラムで数秒、必要とする非常に大きなプログラムで数分かかります（40 MB のプログラムで
  3 分）。上限（`GOTREESHAKE_REFLFLOW_BUDGET`、1e9 個の事実）を超えた場合は、リフレクションの許可リストだけを使わずに
  ビルドします（他の削減は行います）。
* Go 1.27.5 と Go 1.28rc1 で検証しています（開発は Go 1.27.1）。go-treeshake は GOROOT のリンカと、runtime・標準ライブラリのいくつかのファイルに、文字列の
  一致を手がかりにパッチを当てます。一致しない場合はエラーで止まります。

## ライセンス

Apache License 2.0 です。[LICENSE](LICENSE) を参照してください。

go-treeshake が手元で作るパッチ版リンカは、手元の Go のソースツリーからビルドされます。Go のソースは Go プロジェクトの
BSD 系ライセンスで配布されています。
