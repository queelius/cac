# LaTeX & KaTeX Math Preview Example

Open **Preview** (`Alt+Shift+M`) from a session in this repository and select `[MD] examples/latex-math.md` from the dropdown.

## Inline Math

Euler's identity $e^{i\pi} + 1 = 0$ connects five fundamental constants. For a random variable $X \sim \mathcal{N}(\mu, \sigma^2)$, the standardized score is $Z = (X - \mu)/\sigma$.

## Display Equations

Gaussian density:

$$
f(x \mid \mu, \sigma^2) = \frac{1}{\sqrt{2\pi\sigma^2}} \exp\!\left(-\frac{(x - \mu)^2}{2\sigma^2}\right)
$$

Bayes' theorem for a posterior distribution over parameters $\theta$:

$$
p(\theta \mid \mathcal{D}) = \frac{p(\mathcal{D} \mid \theta)\, p(\theta)}{\int_{\Theta} p(\mathcal{D} \mid \theta')\, p(\theta')\, d\theta'}
$$

## Aligned Derivations

$$
\begin{aligned}
\log p(x) &= \log \int p(x, z)\, dz \\
          &= \log \int q(z) \frac{p(x, z)}{q(z)}\, dz \\
          &\ge \mathbb{E}_{q(z)}\!\left[\log \frac{p(x, z)}{q(z)}\right] = \mathcal{L}(q)
\end{aligned}
$$

## Matrices & Linear Algebra

For a symmetric positive-definite matrix $A \in \mathbb{R}^{n \times n}$, its eigendecomposition is $A = Q \Lambda Q^\top$:

$$
A = \begin{pmatrix}
a_{11} & a_{12} & \cdots & a_{1n} \\
a_{21} & a_{22} & \cdots & a_{2n} \\
\vdots & \vdots & \ddots & \vdots \\
a_{n1} & a_{n2} & \cdots & a_{nn}
\end{pmatrix},
\qquad
\det(A) = \prod_{i=1}^{n} \lambda_i
$$

## Code & Math Together

Inline code like `f(x) = $not_math$` stays literal and is never mangled by KaTeX:

```bash
# Compile the sibling LaTeX example to test live PDF preview:
cd examples && pdflatex paper.tex
```
